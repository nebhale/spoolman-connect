// Unresolved bookings and older versions use local machine/time keys.
// Only Connect UUIDs can identify a row in Jobs.
const connectID = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

export function indexJobUsage(rows) {
  const index = new Map();
  function add(row, entry, status, spoolID) {
    if (!(entry?.mm > 0) || !connectID.test(entry.job)) return;
    const records = index.get(entry.job) ?? [];
    records.push({row, job:entry.job, tool:row.tool, section:entry.section ?? 0, spoolID, status, mm:entry.mm, grams:entry.grams});
    index.set(entry.job, records);
  }
  for (const row of rows) {
    for (const entry of row.history ?? []) add(row, entry, entry.state, entry.spool_id);
    for (const entry of Object.values(row.open_prints ?? {})) add(row, entry, 'toBook', 0);
    for (const entry of row.measured ?? []) add(row, entry, 'jobWaiting', entry.spool_id);
    if (row.pending_mm > 0 && !row.pending_correction) {
      add(row, {...row.pending_print, mm:row.pending_mm}, 'needsReview', row.pending_spool_id || row.spool_id);
    }
  }
  return index;
}

export function jobUsage(index, jobId) {
  const groups = new Map();
  for (const record of index.get(jobId) ?? []) {
    // Corrections always move the full amount, including any part of
    // the same booking that was previously reviewed by hand.
    const status = record.section && record.status === 'reviewed' ? 'confirmed' : record.status;
    const key = JSON.stringify([record.row.device, record.section, record.tool, record.spoolID, status]);
    const totals = groups.get(key) ?? {...record, mm:0, grams:0};
    if (record.status === 'reviewed') totals.status = 'reviewed';
    totals.mm += record.mm;
    totals.grams = totals.grams != null && record.grams > 0 ? totals.grams + record.grams : null;
    groups.set(key, totals);
  }
  return [...groups.values()].sort((a,b) => a.tool.localeCompare(b.tool, undefined, {numeric:true}) ||
    a.section - b.section || a.spoolID - b.spoolID || a.status.localeCompare(b.status));
}

export function sectionRows(lines) {
  return [...Map.groupBy(lines, (entry) => entry.section)]
    .sort(([a], [b]) => a - b)
    .map(([number, entries]) => ({number, cells:Map.groupBy(entries, (entry) => entry.tool)}));
}

export function canCorrectSection(lines, entry) {
  const {row, job, section, spoolID, status} = entry;
  if (!section || !spoolID || !['confirmed','reviewed'].includes(status)) return false;
  const matches = (p) => p?.job === job && p.section === section;
  if (row.pending_mm > 0) return !!row.pending_correction && matches(row.pending_print);
  return !matches(row.active_section) && !lines.some((other) => other !== entry && other.row === row && matches(other));
}

export function correctionNotice(t, row) {
  const transfer = row.pending_correction;
  return t('correctionInterrupted').replace('{from}', '#' + transfer.from_spool_id).replace('{to}', '#' + transfer.spool_id);
}

// Booking history preserves individual booking outcomes. Match each row
// to the same whole section that Jobs would change, including open usage
// that might be hidden by the current history filter.
export function historyCorrection(lines, entry) {
  const line = lines.find((item) => item.row.device === entry.row.device && item.tool === entry.row.tool &&
    item.job === entry.job && item.section === entry.section && item.spoolID === entry.spool_id);
  return line && canCorrectSection(lines, line) ? line : undefined;
}

export function correctionOptions(spools) {
  return spools.filter((spool) => !spool.archived)
    .map((spool) => ({value:spool.id, label:spool.filament.name + ' #' + spool.id}))
    .sort((a,b) => a.label.localeCompare(b.label, undefined, {numeric:true}));
}

export function correctionError(error) {
  return error.code === 'spoolman-connect/CREDIT_UNAVAILABLE' ? 'creditUnavailable' :
    error.code === 'spoolman-connect/TARGET_UNAVAILABLE' ? 'targetUnavailable' :
    error.status === 403 ? 'noPermission' : error.status === 409 ? 'assignmentChanged' : 'writeError';
}
