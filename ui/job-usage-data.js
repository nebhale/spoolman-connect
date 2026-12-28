// Unresolved bookings and older versions use local machine/time keys.
// Only Connect UUIDs can identify a row in Jobs.
const connectID = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

export function indexJobUsage(rows) {
  const index = new Map();
  function add(row, entry, status, spoolID) {
    if (!(entry?.mm > 0) || !connectID.test(entry.job)) return;
    const records = index.get(entry.job) ?? [];
    records.push({tool:row.tool, section:entry.section ?? 0, spoolID, status, mm:entry.mm, grams:entry.grams});
    index.set(entry.job, records);
  }
  for (const row of rows) {
    for (const entry of row.history ?? []) add(row, entry, entry.state, entry.spool_id);
    for (const entry of Object.values(row.open_prints ?? {})) add(row, entry, 'toBook', 0);
    for (const entry of row.measured ?? []) add(row, entry, 'jobWaiting', entry.spool_id);
    if (row.pending_mm > 0) {
      add(row, {...row.pending_print, mm:row.pending_mm}, 'needsReview', row.pending_spool_id || row.spool_id);
    }
  }
  return index;
}

export function jobUsage(index, jobId) {
  const groups = new Map();
  for (const record of index.get(jobId) ?? []) {
    const key = JSON.stringify([record.section, record.tool, record.spoolID, record.status]);
    const totals = groups.get(key) ?? {...record, mm:0, grams:0};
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
