package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"
	"github.com/tomatemozzarella/spoolman-connect/internal/storage"
)

type historyFleet struct {
	testPrinterService
	read func(deviceapi.JobHistoryParams) (deviceapi.JobPage, error)
}

func (f historyFleet) JobHistory(_ context.Context, p deviceapi.JobHistoryParams) (deviceapi.JobPage, error) {
	return f.read(p)
}

func TestBackfillJobs(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { checkBackfillJobs(t, sqliteGrants(t.TempDir())) })
	t.Run("PostgreSQL", func(t *testing.T) { checkBackfillJobs(t, postgresGrants(t, t.TempDir())) })
}

func checkBackfillJobs(t *testing.T, grants wirerpc.Grants) {
	ctx := t.Context()
	db, _, err := storage.Open(ctx, *grants.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &spoolman{database: db, base: "http://spoolman"}
	m := &module{}
	m.spool.Store(s)
	start := time.Date(2026, 12, 26, 11, 46, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	local := func(number string, seconds int) string { return fmt.Sprintf("%s/%d", number, at(seconds).UnixNano()) }
	book := func(number string, seconds int) bookedUsage {
		return bookedUsage{Job: local(number, seconds), Name: "part.bgcode", At: at(5), State: "confirmed", SpoolID: 7, MM: 25, Grams: .07}
	}
	a := assignment{ScopeID: endpointID(s.seed()), DeviceID: "xl", ToolID: "0", SpoolID: 7, Version: 3,
		Baseline: &reading{Epoch: 1, MM: 340}, Pending: 35, PendingReason: "unconfirmed", PendingSpool: 8,
		PendingPrint: openUsage{Job: local("7", -1), Name: "part.bgcode"},
		UsageDays:    map[string]usageDay{"2026-12-26": {Total: usageTotals{MM: 20}}},
		History: []bookedUsage{
			book(`"7"`, 0), book("7", -2), book("7", -2), book("7", -2), book("7", -3), book("7", 60),
			book("7", 91), book("8", 10), book("9", 20), book("7", 5), book("7", 5), book("7", 5),
		}}
	a.History[2].Name = "different.bgcode"
	a.History[3].At = at(-1)
	a.History[9].Job = secondJob
	a.History[10].Job = "7/bad"
	a.History[11].Job = ""
	key := assignmentKey(s, "xl", "0")
	oldKey := assignmentKey(s, "xl", "1")
	other := assignmentKey(s, "core", "0")
	isolated := assignmentKey(&spoolman{base: "other"}, "xl", "0")
	// Older imports lack device metadata. Resolve the key from the visible tool.
	open := assignment{Prints: map[string]openUsage{"original": {Job: local("7", -1), Name: "part.bgcode", MM: 44}}}
	core := assignment{ScopeID: a.ScopeID, DeviceID: "core", ToolID: "0", History: []bookedUsage{book("7", 10)}}
	foreign := assignment{ScopeID: endpointID("other"), DeviceID: "xl", ToolID: "0", History: []bookedUsage{book("7", 10)}}
	for k, v := range map[string]assignment{key: a, oldKey: open, other: core, isolated: foreign} {
		if err := s.save(k, v); err != nil {
			t.Fatal(err)
		}
	}
	devices := []deviceapi.Device{{ID: "xl", State: map[string]json.RawMessage{
		"/tools/1/odometer_e": json.RawMessage("40"), "/tools/1/odometer_id": json.RawMessage("1"),
	}}, {ID: "core"}}
	job := func(id, num string, from, to int) deviceapi.Job {
		end := at(to)
		return deviceapi.Job{ID: id, DeviceJobID: num, Started: at(from), Ended: &end, Path: "/usb/part.bgcode"}
	}
	const third = "0199e3a4-9c0e-7d42-8d25-6a1f0c3b7e96"
	const fourth = "0199e3a4-9c0e-7d42-8d25-6a1f0c3b7e97"
	fail := true
	var requests []string
	m.fleet = historyFleet{read: func(q deviceapi.JobHistoryParams) (deviceapi.JobPage, error) {
		requests = append(requests, q.ID+"/"+q.Cursor)
		if q.Principal != "" || q.From.After(at(10)) {
			t.Fatalf("history query: %+v", q)
		}
		switch q.ID + "/" + q.Cursor {
		case "xl/":
			if !q.From.Equal(at(-3)) {
				t.Fatalf("earliest observation: %v", q.From)
			}
			return deviceapi.JobPage{Items: []deviceapi.Job{job(secondJob, "7", 90, 150), job(third, "8", 9, 40)}, Cursor: "next"}, nil
		case "xl/next":
			if fail {
				return deviceapi.JobPage{}, errors.New("history unavailable")
			}
			// A second match for 8 across pages makes the booking ambiguous.
			return deviceapi.JobPage{Items: []deviceapi.Job{job(firstJob, "7", 0, 60), job(fourth, "8", 0, 12)}}, nil
		case "core/":
			return deviceapi.JobPage{Items: []deviceapi.Job{job(third, "7", 0, 60)}}, nil
		}
		t.Fatalf("unexpected query: %+v", q)
		return deviceapi.JobPage{}, nil
	}}
	check := func(k string, want assignment) {
		t.Helper()
		got, err := s.load(k)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("load %s: %v\ngot  %+v\nwant %+v", k, err, got, want)
		}
	}
	// Compare to the stored form, including the schema and storage defaults.
	load := func(key string) assignment {
		t.Helper()
		a, err := s.load(key)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a, open, core, foreign = load(key), load(oldKey), load(other), load(isolated)
	m.backfillJobs(ctx, s, devices)
	check(key, a)
	check(oldKey, open)
	core.History[0].Job = third
	check(other, core)
	fail = false
	m.backfillJobs(ctx, s, devices)
	a.History[0].Job = firstJob
	a.History[1].Job = firstJob
	a.History[6].Job = secondJob
	a.PendingPrint.Job = firstJob
	a.Version++
	check(key, a)
	entry := open.Prints["original"]
	entry.Job = firstJob
	open.Prints["original"] = entry
	open.Version++
	check(oldKey, open)
	check(isolated, foreign)
	// Restart with the same store. Even unmatched bookings have been checked.
	restarted := &spoolman{database: db, base: s.base}
	m.spool.Store(restarted)
	m.backfillJobs(ctx, restarted, devices)
	if want := []string{"xl/", "xl/next", "core/", "xl/", "xl/next"}; !reflect.DeepEqual(requests, want) {
		t.Fatalf("history calls: %v", requests)
	}
}

func TestJobBackfillRechecksChangesAndRestoredBookings(t *testing.T) {
	ctx := t.Context()
	m := &module{}
	if _, err := m.configureReporting(ctx, settings{URL: "http://spoolman"}, sqliteGrants(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	defer m.database.Close()
	s := m.spool.Load()
	devices := []deviceapi.Device{{ID: "xl"}}
	key := assignmentKey(s, "xl", "0")
	start := time.Now().UTC().Add(-time.Hour)
	end := start.Add(time.Minute)
	local := fmt.Sprintf("42/%d", start.UnixNano())
	legacy := assignment{DeviceID: "xl", ScopeID: endpointID(s.seed()), ToolID: "0", History: []bookedUsage{{Job: local, MM: 50, SpoolID: 7, At: end}}}
	if err := s.save(key, legacy); err != nil {
		t.Fatal(err)
	}
	calls := 0
	m.fleet = historyFleet{read: func(q deviceapi.JobHistoryParams) (deviceapi.JobPage, error) {
		calls++
		if calls == 1 {
			// Simulate a position change while awaiting the host response.
			unlock := m.lockPosition(key)
			defer unlock()
			newer := legacy
			newer.Version++
			newer.SpoolID = 15
			if err := s.save(key, newer); err != nil {
				t.Fatal(err)
			}
		}
		return deviceapi.JobPage{Items: []deviceapi.Job{{ID: firstJob, DeviceJobID: "42", Started: start, Ended: &end}}}, nil
	}}
	check := func(want string, spool int) {
		t.Helper()
		current := m.spool.Load()
		m.backfillJobs(ctx, current, devices)
		a, err := current.load(key)
		if err != nil || len(a.History) != 1 || a.History[0].Job != want || a.SpoolID != spool {
			t.Fatalf("unexpected position: %+v, %v", a, err)
		}
	}
	check(local, 15)
	check(firstJob, 15)
	check(firstJob, 15)
	if calls != 2 {
		t.Fatalf("unexpected retry count: %d", calls)
	}
	if err := m.activateDatabaseRestore(ctx, backupData{Preferences: portableSettings(settings{})}, map[string]assignment{key: legacy}); err != nil {
		t.Fatal(err)
	}
	check(firstJob, 0)
	if calls != 3 {
		t.Fatalf("restored history not scanned: %d", calls)
	}
}
