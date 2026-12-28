package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
)

const (
	firstRun  = "0199e3a4-5bb5-7aac-8a2c-9c3982e6373f"
	secondRun = "0199e3a4-5bb6-7aac-8a2c-9c3982e6373f"
)

type printFleet struct {
	testPrinterService
	jobs deviceapi.Jobs
}

func (f *printFleet) Jobs(_ context.Context, p deviceapi.JobsParams) (deviceapi.Jobs, error) {
	if p.ID != "printer" {
		return deviceapi.Jobs{}, fmt.Errorf("unknown device %s", p.ID)
	}
	return f.jobs, nil
}

func TestConnectRunIdentity(t *testing.T) {
	d := deviceapi.Device{ID: "printer", Connected: true, State: map[string]json.RawMessage{
		"/job/id": json.RawMessage(`"7"`), "/job/display": json.RawMessage(`"part.bgcode"`),
		"/tools/0/odometer_id": json.RawMessage("1"), "/tools/1/odometer_id": json.RawMessage("1"),
	}}
	fleet := &printFleet{testPrinterService: testPrinterService{[]deviceapi.Device{d}}}
	m := &module{fleet: fleet}
	if _, err := m.configureReporting(t.Context(), settings{URL: "http://spoolman"}, sqliteGrants(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	defer m.database.Close()
	s := m.spool.Load()
	var debits []string
	s.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			debits = append(debits, r.URL.Path+" "+string(body))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	key := assignmentKey(s, d.ID, "0")
	sample := func(state string, mm int) {
		t.Helper()
		d.State["/state"] = json.RawMessage(`"` + state + `"`)
		d.State["/tools/0/odometer_e"] = json.RawMessage(fmt.Sprint(mm))
		d.State["/tools/1/odometer_e"] = json.RawMessage(fmt.Sprint(mm * 2))
		m.samplePrinter(t.Context(), s, d.ID, trackingRequest{})
	}
	// No start event on startup. The second print reuses both the file and
	// printer job number, and the idle sample between them was missed.
	for i, id := range []string{firstRun, secondRun} {
		a, err := s.load(key)
		if err != nil {
			t.Fatal(err)
		}
		a.SpoolID = 5 + i
		if err := s.save(key, a); err != nil {
			t.Fatal(err)
		}
		fleet.jobs.Current = &deviceapi.Job{ID: id, DeviceJobID: "7", Started: time.Now()}
		sample("PRINTING", i*30)
		sample("PRINTING", i*30+20)
		if i == 1 {
			ended := time.Now()
			fleet.jobs.Last = fleet.jobs.Current
			fleet.jobs.Last.Ended = &ended
			fleet.jobs.Current = nil
			sample("STOPPED", i*30+30)
			sample("STOPPED", i*30+30)
		} else {
			sample("PRINTING", i*30+30)
		}
	}
	a, err := s.load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.History) != 2 || a.History[0].Job != firstRun || a.History[0].SpoolID != 5 || a.History[0].MM != 30 ||
		a.History[1].Job != secondRun || a.History[1].SpoolID != 6 || a.History[1].MM != 30 {
		t.Fatalf("bookings by run: %+v", a.History)
	}
	b, err := s.load(assignmentKey(s, d.ID, "1"))
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]float64{}
	for _, entry := range b.Prints {
		open[entry.Job] += entry.MM
	}
	if len(open) != 2 || open[firstRun] != 60 || open[secondRun] != 60 {
		t.Fatalf("unassigned usage by run: %+v", b.Prints)
	}
	response := serveReadPage(t, m, "/job-usage", "ids="+firstRun+","+secondRun)
	var report jobReport
	if err := json.Unmarshal(response.Body, &report); err != nil || len(report.Jobs) != 2 {
		t.Fatalf("read measured runs: %s", response.Body)
	}
	for _, id := range []string{firstRun, secondRun} {
		if summary := report.Jobs[id]; summary == nil || summary.MM != 90 || summary.Status != "to_book" {
			t.Fatalf("wrong summary for %s: %+v", id, summary)
		}
	}
	if !slices.Equal(debits, []string{
		`/api/v1/spool/5/use {"use_length":20}`, `/api/v1/spool/5/use {"use_length":10}`,
		`/api/v1/spool/6/use {"use_length":20}`, `/api/v1/spool/6/use {"use_length":10}`,
	}) {
		t.Fatalf("unexpected debits: %v", debits)
	}
}

func TestLateRunIdentityRequiresTheBaselineInsideThePrint(t *testing.T) {
	d := deviceapi.Device{ID: "printer", Connected: true, State: map[string]json.RawMessage{
		"/job/id": json.RawMessage("7"), "/state": json.RawMessage(`"PRINTING"`),
	}}
	f := &printFleet{}
	m := &module{fleet: f}
	start := time.Now()
	observed := start.Add(time.Minute).UnixNano()
	localKey := fmt.Sprintf("7/%d", start.UnixNano())
	for _, tc := range []struct {
		name     string
		machine  string
		started  time.Time
		baseline int64
		want     string
	}{
		{"first observation before host lookup", "7", start, start.Add(time.Second).UnixNano(), firstRun},
		{"old baseline of reused machine number", "7", start, start.Add(-time.Minute).UnixNano(), ""},
		{"snapshot predates host row", "7", start.Add(time.Hour), start.UnixNano(), localKey},
		{"different machine number", "9", start, start.UnixNano(), localKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.jobs.Current = &deviceapi.Job{ID: firstRun, DeviceJobID: tc.machine, Started: tc.started}
			job := m.printAt(t.Context(), d, "", observed)
			before := assignment{SpoolID: 5, Baseline: &reading{MM: 20, Epoch: 1, Job: &printReading{ID: "7", Active: true, Started: tc.baseline}}}
			next, _ := advance(before, &reading{MM: 30, Epoch: 1, Job: job})
			if next.Pending != 10 || next.PendingPrint.Job != tc.want {
				t.Fatalf("pending usage: %+v", next.PendingPrint)
			}
		})
	}
}
