package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/tomatemozzarella/spoolman-connect/internal/storage"
)

// A legacy job key contains the raw firmware number and the time this
// position first observed the print. The number itself may contain slashes.
type legacyBooking struct {
	local, name, machine string
	seen, booked         time.Time
	historyID            *int64
	openKey              string
	match                string
	ambiguous            bool
}

// Apply the v0.7 Jobs view's [start,end) rule. Connect can record a start
// up to two seconds late. That exception needs a matching filename and,
// for a settled booking, a debit no earlier than the start.
func (b *legacyBooking) consider(job deviceapi.Job) {
	if job.Started.IsZero() || job.Ended == nil || !job.Ended.After(job.Started) || !b.seen.Before(*job.Ended) {
		return
	}
	if b.seen.Before(job.Started) {
		file := job.Path[strings.LastIndexByte(job.Path, '/')+1:]
		if job.Started.Sub(b.seen) > 2*time.Second || b.name == "" ||
			(b.name != job.DisplayName && b.name != file) || (b.historyID != nil && b.booked.Before(job.Started)) {
			return
		}
	}
	if !connectJobID.MatchString(job.ID) || (b.match != "" && b.match != job.ID) {
		b.ambiguous = true
	}
	b.match = job.ID
}

type positionBackfill struct {
	key      string
	version  uint64
	bookings []*legacyBooking
}

func (p *positionBackfill) add(b *legacyBooking, mm float64) {
	i := strings.LastIndexByte(b.local, '/')
	if i < 1 || mm <= 0 {
		return
	}
	nanos, err := strconv.ParseUint(b.local[i+1:], 10, 63)
	if err != nil || nanos == 0 {
		return
	}
	b.machine = machineJobID(b.local[:i])
	if b.machine == "" {
		return
	}
	b.seen = time.Unix(0, int64(nanos)).UTC()
	p.bookings = append(p.bookings, b)
}

func readBackfill(ctx context.Context, db *storage.Store, key string) (positionBackfill, error) {
	p := positionBackfill{key: key}
	err := db.Snapshot(ctx, func(snapshot *storage.Snapshot) error {
		a, _, err := decodeDatabasePosition(snapshot.PositionParts(key, 0, false, false))
		if err != nil {
			return err
		}
		p.version = a.Version
		history, err := snapshot.LegacyBookings(key)
		if err != nil {
			return err
		}
		for id, entry := range history {
			p.add(&legacyBooking{local: entry.Job, name: entry.Name, booked: entry.At, historyID: &id}, entry.MM)
		}
		for k, entry := range a.Prints {
			if k != "" {
				p.add(&legacyBooking{local: entry.Job, name: entry.Name, openKey: k}, entry.MM)
			}
		}
		p.add(&legacyBooking{local: a.PendingPrint.Job, name: a.PendingPrint.Name}, a.Pending)
		return nil
	})
	return p, err
}

// Page once per printer across all its tools. A second plausible print on
// a later page invalidates a match, so never write a partial scan.
func (m *module) matchHistory(ctx context.Context, device string, positions []positionBackfill) error {
	query := deviceapi.JobHistoryParams{ID: device, Limit: deviceapi.MaxPageLimit}
	byNumber := make(map[string][]*legacyBooking)
	for _, p := range positions {
		for _, b := range p.bookings {
			byNumber[b.machine] = append(byNumber[b.machine], b)
			if query.From.IsZero() || b.seen.Before(query.From) {
				query.From = b.seen
			}
		}
	}
	if len(byNumber) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	for {
		rpc, cancel := context.WithTimeout(ctx, trackingInterval)
		page, err := m.fleet.JobHistory(rpc, query)
		cancel()
		if err != nil {
			return err
		}
		for _, job := range page.Items {
			for _, b := range byNumber[job.DeviceJobID] {
				b.consider(job)
			}
		}
		if page.Cursor == "" {
			return nil
		}
		if seen[page.Cursor] {
			return errors.New("repeated job history cursor")
		}
		seen[page.Cursor] = true
		query.Cursor = page.Cursor
	}
}

// Recheck the position after the host calls. A concurrent assignment,
// booking or restore must never be overwritten by the earlier snapshot.
func (m *module) applyBackfill(ctx context.Context, s *spoolman, p positionBackfill) (bool, error) {
	unlock := m.lockPosition(p.key)
	defer unlock()
	if m.spool.Load() != s {
		return false, nil
	}
	a, _, err := decodeDatabasePosition(s.database.PositionParts(ctx, p.key, 0, false, false))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if a.Version != p.version {
		return false, nil
	}
	err = s.database.Update(ctx, func(tx *storage.Write) error {
		changed := false
		for _, b := range p.bookings {
			if b.match == "" || b.ambiguous {
				continue
			}
			switch {
			case b.historyID != nil:
				if err := tx.ResolveBooking(p.key, b.local, b.match, *b.historyID); err != nil {
					return err
				}
			case b.openKey != "":
				entry := a.Prints[b.openKey]
				entry.Job = b.match
				a.Prints[b.openKey] = entry
				changed = true
			default:
				a.PendingPrint.Job = b.match
				changed = true
			}
		}
		if changed {
			a.Version++
			head, err := databaseHead(a)
			if err != nil {
				return err
			}
			if err := tx.SaveHead(p.key, head); err != nil {
				return err
			}
		}
		return tx.FinishJobBackfill(p.key)
	})
	return err == nil, err
}

func (m *module) backfillPrinter(ctx context.Context, s *spoolman, device string, keys []string) error {
	var positions []positionBackfill
	for _, key := range keys {
		p, err := readBackfill(ctx, s.database, key)
		if errors.Is(err, os.ErrNotExist) {
			delete(s.backfillPending, key)
			continue
		}
		if err != nil {
			return err
		}
		positions = append(positions, p)
	}
	if err := m.matchHistory(ctx, device, positions); err != nil {
		return err
	}
	for _, p := range positions {
		done, err := m.applyBackfill(ctx, s, p)
		if done {
			delete(s.backfillPending, p.key)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Fleet sweeps retry interrupted work and discover previously absent
// printers. Completed positions stay marked across restarts.
func (m *module) backfillJobs(ctx context.Context, s *spoolman, devices []deviceapi.Device) {
	if s.database == nil || !s.backfillRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.backfillRunning.Store(false)
	if s.backfillPending == nil {
		pending, err := s.database.JobBackfillPositions(ctx, endpointID(s.seed()))
		if err != nil {
			logFailure("job_backfill_failed", err, "")
			return
		}
		s.backfillPending = pending
	}
	if len(s.backfillPending) == 0 {
		return
	}
	byDevice := make(map[string][]string)
	for key, device := range s.backfillPending {
		if device != "" {
			byDevice[device] = append(byDevice[device], key)
		}
	}
	for _, d := range devices {
		if m.spool.Load() != s || ctx.Err() != nil {
			return
		}
		if d.Retired || d.ID == "" {
			continue
		}
		keys := byDevice[d.ID]
		for _, tool := range positions(d) {
			key := assignmentKey(s, d.ID, string(tool.ID))
			if device, ok := s.backfillPending[key]; ok && device == "" {
				keys = append(keys, key)
			}
		}
		if len(keys) > 0 {
			if err := m.backfillPrinter(ctx, s, d.ID, keys); err != nil {
				logFailure("job_backfill_failed", err, "device=%q", d.ID)
			}
		}
	}
}
