package main

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/tomatemozzarella/spoolman-connect/internal/httpapi"
	"github.com/tomatemozzarella/spoolman-connect/internal/storage"
)

const maxJobBatch = 50

type jobBooking struct {
	Tool    string     `json:"tool"`
	SpoolID int        `json:"spool_id,omitempty"`
	MM      float64    `json:"mm"`
	Grams   float64    `json:"grams,omitempty"`
	State   string     `json:"state"`
	Reason  string     `json:"reason,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	Retried bool       `json:"retried,omitempty"`
}

type jobSummary struct {
	MM      float64        `json:"mm"`
	Grams   float64        `json:"grams,omitempty"`
	Status  string         `json:"status"`
	Spools  map[int]string `json:"spools,omitempty"`
	Legacy  bool           `json:"legacy,omitempty"`
	Entries []jobBooking   `json:"entries,omitempty"`
}

type jobReport struct {
	Unit string                 `json:"usage_unit"`
	Jobs map[string]*jobSummary `json:"jobs"`
}

func (m *module) jobUsage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ids := []string{id}
	if id == "" {
		ids = strings.Split(r.URL.Query().Get("ids"), ",")
	}
	if len(ids) > maxJobBatch || slices.ContainsFunc(ids, func(id string) bool { return !connectJobID.MatchString(id) }) {
		httpapi.Problem(w, 400, "Supply between 1 and 50 Connect print UUIDs.")
		return
	}
	s := m.spool.Load()
	if s == nil || s.invalid || s.database == nil {
		httpapi.Problem(w, 503, "The booking history is unavailable.")
		return
	}
	principal := routesapi.PrincipalOf(r)
	devices, err := m.devices(r.Context(), principal)
	if err != nil {
		httpapi.Problem(w, 503, "The printer list could not be loaded.")
		return
	}
	report := jobReport{Unit: s.usageUnit, Jobs: make(map[string]*jobSummary)}
	for _, device := range devices {
		if device.Retired || device.ID == "" {
			continue
		}
		if err := m.addPrinterUsage(r.Context(), s, principal, device.ID, ids, id != "", report.Jobs); err != nil {
			logFailure("job_usage_failed", err, "device=%q", device.ID)
			httpapi.Problem(w, 503, "The booking history could not be loaded.")
			return
		}
	}
	if m.spool.Load() != s {
		httpapi.Problem(w, 409, "The Spoolman connection changed. Refresh the view.")
		return
	}
	httpapi.JSONResponse(w, report)
}

func (m *module) addPrinterUsage(ctx context.Context, s *spoolman, principal, device string, ids []string, detail bool, result map[string]*jobSummary) error {
	var records []storage.Position
	err := s.database.Snapshot(ctx, func(snapshot *storage.Snapshot) error {
		var err error
		records, err = snapshot.JobPositions(endpointID(s.seed()), device, ids, deviceapi.MaxPageLimit)
		return err
	})
	if err != nil {
		return err
	}

	// Fetch legacy evidence at most once per visible printer, outside the DB
	// snapshot. An unavailable host history cannot invalidate direct UUIDs.
	var history *deviceapi.JobPage
	add := func(key string, entry jobBooking) {
		legacy := strings.Contains(key, "/")
		if legacy {
			if history == nil {
				page, err := m.fleet.JobHistory(ctx, deviceapi.JobHistoryParams{
					Principal: principal, ID: device, Limit: deviceapi.MaxPageLimit,
				})
				history = &deviceapi.JobPage{}
				if err == nil {
					history = &page
				}
			}
			key = legacyRun(key, *history)
		}
		if !slices.Contains(ids, key) {
			return
		}
		summary := result[key]
		if summary == nil {
			summary = &jobSummary{Status: "booked", Spools: make(map[int]string)}
			result[key] = summary
		}
		summary.Legacy = summary.Legacy || legacy
		if entry.SpoolID > 0 {
			summary.Spools[entry.SpoolID] = s.usageProfile(entry.SpoolID).color
		}
		summary.add(entry, detail)
	}
	for _, record := range records {
		a, _, err := decodeDatabasePosition(record, 0, nil)
		if err != nil {
			return err
		}
		for _, entry := range s.visibleHistory(a.History) {
			item := jobBooking{Tool: a.ToolID, SpoolID: entry.SpoolID, MM: entry.MM, Grams: entry.Grams,
				State: entry.State, Reason: entry.Reason, Retried: entry.Retried}
			if !entry.At.IsZero() {
				item.At = &entry.At
			}
			add(entry.Job, item)
		}
		if a.Pending > 0 {
			s.checkPendingConnection(&a)
			state := "needs_review"
			if a.PendingReason == "offline" {
				state = "waiting"
			}
			add(a.PendingPrint.Job, jobBooking{Tool: a.ToolID, SpoolID: a.DebitSpool(), MM: a.Pending,
				Grams: s.grams(a.DebitSpool(), a.Pending), State: state, Reason: a.PendingReason, Retried: a.Attempt != nil && a.Attempt.Retried})
		}
		for _, print := range slices.Sorted(maps.Keys(a.Prints)) {
			entry := a.Prints[print]
			add(entry.Job, jobBooking{Tool: a.ToolID, MM: entry.MM, State: "to_book"})
		}
	}
	return nil
}

func (s *jobSummary) add(entry jobBooking, detail bool) {
	// A partial weight would understate use when one spool is unknown.
	if entry.Grams > 0 && (s.MM == 0 || s.Grams > 0) {
		s.Grams += entry.Grams
	} else {
		s.Grams = 0
	}
	s.MM += entry.MM
	switch entry.State {
	case "needs_review":
		s.Status = entry.State
	case "to_book":
		if s.Status != "needs_review" {
			s.Status = entry.State
		}
	case "waiting":
		if s.Status == "booked" {
			s.Status = entry.State
		}
	}
	if detail {
		s.Entries = append(s.Entries, entry)
	}
}

// Legacy keys combine the raw machine ID and the local first observation
// in Unix nanoseconds. A filename or a machine number alone proves nothing.
func legacyRun(key string, history deviceapi.JobPage) string {
	i := strings.LastIndexByte(key, '/')
	if i <= 0 || len(history.Items) == 0 {
		return ""
	}
	start, err := strconv.ParseInt(key[i+1:], 10, 64)
	if err != nil || start <= 0 {
		return ""
	}
	at := time.Unix(0, start)
	if history.Cursor != "" {
		oldest := history.Items[len(history.Items)-1].Ended
		if oldest == nil || !at.After(*oldest) {
			return "" // Another candidate may be on a page we didn't read.
		}
	}
	machine := machineJobID(key[:i])
	var match string
	for _, run := range history.Items {
		if run.DeviceJobID != machine || machine == "" || run.Started.IsZero() || run.Ended == nil ||
			at.Before(run.Started) || at.After(*run.Ended) {
			continue
		}
		if match != "" || !connectJobID.MatchString(run.ID) {
			return ""
		}
		match = run.ID
	}
	return match
}
