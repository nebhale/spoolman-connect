package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
)

func trackingFrame(device, kind, path string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"path": path})
	raw, _ := json.Marshal(event.Envelope{Subject: "device:" + device, Type: kind, Data: data})
	return raw
}

func TestTrackingWindowFiltersAndCoalescesPrinterSignals(t *testing.T) {
	signal := trackingWindow(busapi.Window{Resync: true, Events: []json.RawMessage{
		trackingFrame("job", event.TypeDeviceJobSettled, ""),
	}, Telemetry: []json.RawMessage{
		trackingFrame("temperature", event.TypeDeviceTelemetrySampled, "/temperature/nozzle"),
		trackingFrame("progress", event.TypeDeviceTelemetrySampled, "/job/progress"),
		trackingFrame("counter", event.TypeDeviceTelemetrySampled, "/tools/0.1/odometer_e"),
		trackingFrame("job", event.TypeDeviceTelemetrySampled, "/tools/0/odometer_e"),
	}})
	if !signal.reconcile || len(signal.devices) != 2 || !signal.devices["job"].urgent {
		t.Fatalf("unexpected signal: %+v", signal)
	}
	if request, exists := signal.devices["counter"]; !exists || request.urgent {
		t.Fatalf("counter update was missing or urgent: %+v", signal)
	}
}

type controlledTrackingFeed chan busapi.Window

func (feed controlledTrackingFeed) Subscribe(ctx context.Context, _ busapi.SubscribeParams, read func(busapi.Window) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case window := <-feed:
			if err := read(window); err != nil {
				return err
			}
		}
	}
}

type observedTrackingFleet struct {
	listed chan struct{}
	read   chan string
}

func (observedTrackingFleet) Jobs(context.Context, deviceapi.JobsParams) (deviceapi.Jobs, error) {
	return deviceapi.Jobs{}, nil
}

func (observedTrackingFleet) JobHistory(context.Context, deviceapi.JobHistoryParams) (deviceapi.JobPage, error) {
	return deviceapi.JobPage{}, nil
}

func (f observedTrackingFleet) List(context.Context, deviceapi.ListParams) (deviceapi.Page, error) {
	f.listed <- struct{}{}
	return deviceapi.Page{}, nil
}
func (f observedTrackingFleet) Get(_ context.Context, query deviceapi.GetParams) (deviceapi.Device, error) {
	f.read <- query.ID
	return deviceapi.Device{ID: query.ID}, nil
}

func TestTrackingSamplesEventPrinterAndReconcilesOnGap(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	feed := make(controlledTrackingFeed, 4)
	fleet := observedTrackingFleet{listed: make(chan struct{}, 8), read: make(chan string, 8)}
	m := &module{trackingFeed: feed, fleet: fleet}
	m.spool.Store(&spoolman{})
	done := make(chan struct{})
	go func() { defer close(done); m.follow(ctx) }()
	defer func() { cancel(); <-done }()
	waitList := func() {
		t.Helper()
		select {
		case <-fleet.listed:
		case <-time.After(4 * time.Second):
			t.Fatal("fleet reconciliation did not run")
		}
	}
	waitList()
	feed <- busapi.Window{}
	waitList()
	feed <- busapi.Window{Events: []json.RawMessage{trackingFrame("specific", event.TypeDeviceJobSettled, "")}}
	select {
	case id := <-fleet.read:
		if id != "specific" {
			t.Fatalf("sampled unexpected printer %q", id)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("event did not trigger a targeted sample")
	}
	feed <- busapi.Window{Resync: true}
	waitList()
}

type blockingTrackingFleet struct {
	observedTrackingFleet
	release <-chan struct{}
}

func (f blockingTrackingFleet) Get(ctx context.Context, query deviceapi.GetParams) (deviceapi.Device, error) {
	f.read <- query.ID
	if query.ID == "slow" {
		select {
		case <-f.release:
		case <-ctx.Done():
			return deviceapi.Device{}, ctx.Err()
		}
	}
	return deviceapi.Device{ID: query.ID}, nil
}

func TestSlowTrackingPrinterDoesNotDelayAnotherEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	feed := make(controlledTrackingFeed, 4)
	observed := observedTrackingFleet{listed: make(chan struct{}, 8), read: make(chan string, 8)}
	release := make(chan struct{})
	fleet := blockingTrackingFleet{observed, release}
	m := &module{trackingFeed: feed, fleet: fleet}
	m.spool.Store(&spoolman{})
	done := make(chan struct{})
	go func() { defer close(done); m.follow(ctx) }()
	defer func() { cancel(); <-done }()
	receive := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(4 * time.Second):
			t.Fatal("fleet list did not run")
		}
	}
	receive(fleet.listed)
	feed <- busapi.Window{}
	receive(fleet.listed)
	for _, id := range []string{"slow", "fast"} {
		feed <- busapi.Window{Events: []json.RawMessage{trackingFrame(id, event.TypeDeviceJobSettled, "")}}
		select {
		case got := <-fleet.read:
			if got != id {
				t.Fatalf("read %q, want %q", got, id)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("printer %q was blocked", id)
		}
	}
	close(release)
}

func TestNewStartSeparatesReusedNumberWithoutIdleSample(t *testing.T) {
	now := time.Now()
	d := deviceapi.Device{ID: "printer", Connected: true, State: map[string]json.RawMessage{
		"/job/id": json.RawMessage("7"), "/state": json.RawMessage(`"PRINTING"`),
		"/tools/0/odometer_id": json.RawMessage("1"),
	}}
	f := &jobFleet{testPrinterService: testPrinterService{[]deviceapi.Device{d}}}
	m := &module{fleet: f}
	s := &spoolman{directory: t.TempDir()}
	m.spool.Store(s)
	first := &deviceapi.Job{ID: firstJob, DeviceJobID: "7", Started: now.Add(-time.Minute)}
	second := &deviceapi.Job{ID: secondJob, DeviceJobID: "7", Started: now}
	sample := func(start *deviceapi.Job, mm string) {
		t.Helper()
		payload, _ := json.Marshal(event.JobStarted{JobID: start.ID, DeviceJobID: "7", Started: start.Started})
		frame, _ := json.Marshal(event.Envelope{Type: event.TypeDeviceJobStarted, Subject: "device:printer", Data: payload})
		signal := trackingWindow(busapi.Window{Events: []json.RawMessage{frame},
			Telemetry: []json.RawMessage{trackingFrame("printer", event.TypeDeviceTelemetrySampled, "/tools/0/odometer_e")}})
		d.State["/tools/0/odometer_e"] = json.RawMessage(mm)
		m.samplePrinter(t.Context(), s, d.ID, signal.devices[d.ID])
	}
	f.jobs.Current = first
	sample(first, "10")
	sample(first, "20")
	f.jobs.Current = second
	sample(second, "25")
	sample(first, "40") // replayed start
	a, err := s.load(assignmentKey(s, d.ID, "0"))
	if err != nil {
		t.Fatal(err)
	}
	totals := map[string]float64{}
	for _, entry := range a.Prints {
		totals[entry.Job] += entry.MM
	}
	if len(f.calls) != 1 || totals[firstJob] != 10 || totals[secondJob] != 15 || a.Unassigned != 5 {
		t.Fatalf("unexpected lookups or attribution: %v, %+v, unassigned %v", f.calls, totals, a.Unassigned)
	}
}
