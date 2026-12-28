package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"
)

const (
	firstJob  = "0199e3a4-9c0e-7d42-8d25-6a1f0c3b7e94"
	secondJob = "0199e3a4-9c0e-7d42-8d25-6a1f0c3b7e95"
)

type jobFleet struct {
	testPrinterService
	jobs  deviceapi.Jobs
	err   error
	calls []deviceapi.JobsParams
}

func (f *jobFleet) Jobs(_ context.Context, p deviceapi.JobsParams) (deviceapi.Jobs, error) {
	f.calls = append(f.calls, p)
	return f.jobs, f.err
}

func TestConnectJobUsage(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { checkConnectJobUsage(t, sqliteGrants(t.TempDir())) })
	t.Run("PostgreSQL", func(t *testing.T) { checkConnectJobUsage(t, postgresGrants(t, t.TempDir())) })
	t.Run("legacy", func(t *testing.T) { checkConnectJobUsage(t, wirerpc.Grants{Data: t.TempDir()}) })
}

func checkConnectJobUsage(t *testing.T, grants wirerpc.Grants) {
	d := deviceapi.Device{ID: "printer", Connected: true, State: map[string]json.RawMessage{
		"/job/id": json.RawMessage("7"), "/job/display": json.RawMessage(`"part.bgcode"`),
		"/tools/0/odometer_id": json.RawMessage("1"), "/tools/1/odometer_id": json.RawMessage("1"),
	}}
	f := &jobFleet{testPrinterService: testPrinterService{[]deviceapi.Device{d}}}
	m := &module{fleet: f}
	if err := m.configure(t.Context(), settings{URL: "http://spoolman"}, grants); err != nil {
		t.Fatal(err)
	}
	if m.database != nil {
		defer m.database.Close()
	}
	s := m.spool.Load()
	key := assignmentKey(s, d.ID, "0")
	if err := s.save(key, assignment{SpoolID: 5}); err != nil {
		t.Fatal(err)
	}
	var debits []string
	s.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			debits = append(debits, string(body))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	sample := func(state string, mm, calls int) {
		t.Helper()
		d.State["/state"] = json.RawMessage(fmt.Sprintf("%q", state))
		d.State["/tools/0/odometer_e"] = json.RawMessage(fmt.Sprint(mm))
		d.State["/tools/1/odometer_e"] = json.RawMessage(fmt.Sprint(mm * 2))
		m.samplePrinter(t.Context(), s, d.ID, trackingRequest{})
		if len(f.calls) != calls {
			t.Fatalf("%s at %d mm: got %d device.jobs calls, want %d", state, mm, len(f.calls), calls)
		}
	}
	// No start event. Capture the counters even before Connect's first write.
	sample("IDLE", 0, 0)
	sample("PRINTING", 0, 1)
	f.err = errors.New("temporarily unavailable")
	sample("PRINTING", 10, 2)
	f.err = nil
	f.jobs.Current = &deviceapi.Job{ID: secondJob, DeviceJobID: "6", Started: time.Now()}
	sample("PRINTING", 20, 3)
	f.jobs.Current = &deviceapi.Job{ID: firstJob, DeviceJobID: "7", Started: time.Now()}
	sample("PRINTING", 20, 4) // Identity arrived without further extrusion.
	check := func(mm float64) {
		t.Helper()
		a, err := s.load(key)
		if err != nil || len(a.History) != 1 || a.History[0].Job != firstJob || a.History[0].MM != mm {
			t.Fatalf("booked usage: %+v, %v", a.History, err)
		}
		b, err := s.load(assignmentKey(s, d.ID, "1"))
		if err != nil || len(b.Prints) != 1 {
			t.Fatalf("open usage: %+v, %v", b.Prints, err)
		}
		for _, print := range b.Prints {
			if print.Job != firstJob || print.MM != mm*2 {
				t.Fatalf("wrong open usage: %+v", print)
			}
		}
	}
	check(20)
	sample("PAUSED", 25, 4)
	sample("RESUMING", 25, 4)
	sample("PRINTING", 30, 4)
	sample("STOPPED", 35, 4)
	check(35)
	if got := strings.Join(debits, ","); got != `{"use_length":10},{"use_length":10},{"use_length":5},{"use_length":5},{"use_length":5}` {
		t.Fatalf("unexpected debits: %s", got)
	}
	// Same machine number and file, after a stop, now identify another print.
	f.jobs.Current = &deviceapi.Job{ID: secondJob, DeviceJobID: "7", Started: time.Now()}
	sample("PRINTING", 35, 5)
	sample("PRINTING", 45, 5)
	a, err := s.load(key)
	if err != nil || len(a.History) != 2 || a.History[1].Job != secondJob || a.History[1].MM != 10 {
		t.Fatalf("reused machine number: %+v, %v", a.History, err)
	}
	for _, call := range f.calls {
		if call.ID != d.ID || call.Principal != "" {
			t.Fatalf("wrong background lookup: %+v", call)
		}
	}
}

func TestConnectJobCache(t *testing.T) {
	now := time.Now()
	f := &jobFleet{}
	m := &module{fleet: f}
	read := func(device, number string, active bool, want string) {
		t.Helper()
		job := &printReading{ID: number, Active: active}
		m.resolveJob(t.Context(), device, job, now.UnixNano())
		if job.ConnectID != want {
			t.Fatalf("%s job %s: got %q, want %q", device, number, job.ConnectID, want)
		}
	}
	f.jobs.Current = &deviceapi.Job{ID: firstJob, DeviceJobID: "7", Started: now}
	read("xl", `"7"`, true, firstJob)
	f.jobs.Current = &deviceapi.Job{ID: secondJob, DeviceJobID: "7", Started: now}
	read("core", "7", true, secondJob)
	read("xl", `"7"`, true, firstJob)
	if len(f.calls) != 2 {
		t.Fatalf("expected one lookup per printer, got %v", f.calls)
	}
	// A new number without an idle sample invalidates the old UUID.
	read("xl", "8", true, "")
	ended := now.Add(-time.Minute)
	f.jobs = deviceapi.Jobs{Last: &deviceapi.Job{ID: firstJob, DeviceJobID: "8", Started: ended, Ended: &ended}}
	read("xl", "8", false, "") // an older print reused the number
	read("xl", "8", true, "")
	f.jobs.Last = &deviceapi.Job{ID: secondJob, DeviceJobID: "8", Started: now, Ended: &now}
	read("xl", "8", false, secondJob)
}

func TestLateConnectJobKeepsPendingDebitAndSpoolSwitch(t *testing.T) {
	a := assignment{SpoolID: 5, Baseline: &reading{MM: 10, Epoch: 1, Job: &printReading{ID: "7", Active: true, Started: 1}},
		Pending: 10, PendingPrint: openUsage{Job: "7/1"}, PendingReason: "unconfirmed"}
	r := &reading{MM: 20, Epoch: 1, Job: &printReading{ID: "7", Active: true, ConnectID: firstJob}}
	if local := a.ResolveJob(r); local != "7/1" || a.PendingPrint.Job != firstJob ||
		a.Pending != 10 || a.PendingReason != "unconfirmed" || a.Baseline.MM != 10 {
		t.Fatalf("pending debit changed: %+v", a)
	}
	a = a.RecordBooking("reviewed", 0, time.Now())
	a = switchAssignment(a, 6, &reading{MM: 20, Epoch: 1, Job: &printReading{ID: "7", Active: true}}, 2)
	if a.DebitSpool() != 5 || a.Pending != 10 || a.PendingPrint.Job != firstJob {
		t.Fatalf("usage before switch: %+v", a)
	}
	a = a.RecordBooking("confirmed", 0, time.Now())
	a, _ = advance(a, &reading{MM: 35, Epoch: 1, Job: &printReading{ID: "7", Active: true, ConnectID: firstJob}})
	if a.DebitSpool() != 6 || a.Pending != 15 || a.PendingPrint.Job != firstJob {
		t.Fatalf("usage after switch: %+v", a)
	}
}
