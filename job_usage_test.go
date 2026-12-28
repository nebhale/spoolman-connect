package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"
)

const missingRun = "0199e3a4-5bb7-7aac-8a2c-9c3982e6373f"

type historyFleet struct {
	testPrinterService
	page  deviceapi.JobPage
	reads []deviceapi.JobHistoryParams
}

func (f *historyFleet) JobHistory(_ context.Context, p deviceapi.JobHistoryParams) (deviceapi.JobPage, error) {
	f.reads = append(f.reads, p)
	return f.page, nil
}

func TestJobUsage(t *testing.T) {
	for name, grant := range map[string]func(*testing.T, string) wirerpc.Grants{
		"SQLite":     func(_ *testing.T, dir string) wirerpc.Grants { return sqliteGrants(dir) },
		"PostgreSQL": postgresGrants,
	} {
		t.Run(name, func(t *testing.T) {
			fleet := &historyFleet{testPrinterService: testPrinterService{[]deviceapi.Device{{ID: "visible"}, {ID: "hidden"}}}}
			m := &module{fleet: fleet}
			if _, err := m.configureReporting(t.Context(), settings{URL: "http://spoolman"}, grant(t, t.TempDir())); err != nil {
				t.Fatal(err)
			}
			defer m.database.Close()
			s := m.spool.Load()
			s.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
				t.Fatalf("read contacted inventory: %s", req.URL)
				return nil, nil
			})
			s.profiles.Store(5, filamentProfile{color: "b1e2cc"})
			save := func(device, tool string, a assignment) string {
				t.Helper()
				a.ScopeID, a.DeviceID, a.ToolID = endpointID(s.seed()), device, tool
				key := assignmentKey(s, device, tool)
				if err := s.save(key, a); err != nil {
					t.Fatal(err)
				}
				return key
			}
			now := time.Now().UTC()
			key := save("visible", "0", assignment{
				SpoolID: 42, PendingSpool: 9, Pending: 25, PendingReason: "timeout", PendingPrint: openUsage{Job: secondRun},
				History: []bookedUsage{
					{Job: firstRun, SpoolID: 5, MM: 2000, Grams: 6, State: "confirmed", At: now},
					{Job: secondRun, SpoolID: 9, MM: 150, Grams: 0.5, State: "reviewed", At: now},
					{Job: firstRun, SpoolID: 1, MM: 400, State: "confirmed", At: now.AddDate(0, 0, -120)},
					{Job: "", SpoolID: 9, MM: 200, State: "confirmed", At: now},
				},
			})
			save("visible", "0.1", assignment{Prints: map[string]openUsage{"1": {Job: secondRun, MM: 225}}})
			save("hidden", "0", assignment{History: []bookedUsage{{Job: missingRun, MM: 70, State: "confirmed", At: now}}})
			before, err := s.load(key)
			if err != nil {
				t.Fatal(err)
			}
			get := func(path, query string) jobReport {
				t.Helper()
				response := serveReadPage(t, m, path, query)
				var report jobReport
				if response.Status != 200 || json.Unmarshal(response.Body, &report) != nil {
					t.Fatalf("unexpected response %d: %s", response.Status, response.Body)
				}
				return report
			}
			report := get("/job-usage", "ids="+firstRun+","+secondRun+","+missingRun)
			first, second := report.Jobs[firstRun], report.Jobs[secondRun]
			if report.Unit != "g" || len(report.Jobs) != 2 || first == nil || second == nil || first.MM != 2000 || first.Grams != 6 ||
				first.Status != "booked" || first.Spools[5] != "b1e2cc" || second.MM != 400 || second.Grams != 0 ||
				second.Status != "needs_review" || len(second.Entries) != 0 || len(fleet.reads) != 0 {
				t.Fatalf("unexpected summaries: %+v %+v", first, second)
			}
			if len(get("/job-usage/"+missingRun, "").Jobs) != 0 {
				t.Fatal("invisible job disclosed")
			}
			detail := get("/job-usage/"+secondRun, "").Jobs[secondRun]
			if detail == nil || len(detail.Entries) != 3 || detail.Entries[0].State != "reviewed" ||
				detail.Entries[1].SpoolID != 9 || detail.Entries[1].Reason != "timeout" || detail.Entries[1].MM != 25 ||
				detail.Entries[2].Tool != "0.1" || detail.Entries[2].State != "to_book" {
				t.Fatalf("unexpected detail: %+v", detail)
			}
			after, err := s.load(key)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("usage read changed assignment: %+v %v", after, err)
			}

			// Match old aggregates by printer, machine ID and observation time.
			old := now.Add(-time.Hour)
			fleet.page.Items = []deviceapi.Job{{ID: missingRun, DeviceJobID: "part/7", Started: old, Ended: &now}}
			save("visible", "2", assignment{History: []bookedUsage{
				{Job: fmt.Sprintf(`"part/7"/%d`, old.Add(time.Minute).UnixNano()), MM: 80, SpoolID: 5, State: "confirmed", At: now},
				{Job: "7/1", Name: "part/7", MM: 1000, SpoolID: 5, State: "confirmed", At: now},
			}})
			legacy := get("/job-usage/"+missingRun, "").Jobs[missingRun]
			if legacy == nil || !legacy.Legacy || legacy.MM != 80 || len(fleet.reads) != 1 ||
				fleet.reads[0].ID != "visible" || fleet.reads[0].Principal != "limited" {
				t.Fatalf("unexpected legacy match: %+v, reads %+v", legacy, fleet.reads)
			}
			fleet.page.Items = append(fleet.page.Items, deviceapi.Job{ID: firstRun, DeviceJobID: "part/7", Started: old, Ended: &now})
			if len(get("/job-usage/"+missingRun, "").Jobs) != 0 {
				t.Fatal("ambiguous legacy match")
			}
		})
	}
}

func TestJobUsageValidatesRequest(t *testing.T) {
	m := &module{}
	for _, query := range []string{"", "ids=7", "ids=" + strings.Repeat(firstRun+",", maxJobBatch) + secondRun} {
		if response := serveReadPage(t, m, "/job-usage", query); response.Status != 400 {
			t.Errorf("invalid query returned %d", response.Status)
		}
	}
	params, _ := json.Marshal(routesapi.Request{Method: http.MethodGet, Path: "/job-usage/" + firstRun})
	response, err := routesapi.Serve(m.routes())(t.Context(), wirerpc.Call{Params: params})
	if err != nil || response.(routesapi.Response).Status != 403 {
		t.Fatalf("unsigned request: %v %v", response, err)
	}
}

func TestLegacyJobWindow(t *testing.T) {
	now := time.Now()
	page := deviceapi.JobPage{Items: []deviceapi.Job{{ID: firstRun, DeviceJobID: "7", Started: now.Add(-time.Hour), Ended: &now}}}
	key := "7/" + strconv.FormatInt(now.Add(-time.Minute).UnixNano(), 10)
	if legacyRun(key, page) != firstRun || legacyRun("7/1", page) != "" {
		t.Fatal("numeric job window mismatch")
	}
	page.Cursor = "remaining"
	if legacyRun(key, page) != "" {
		t.Fatal("linked across incomplete history")
	}
}
