// Both Jobs layouts mount a column component per print. Collect the mounts
// from a render together and only refresh rows that are still on screen.
export function createJobUsage(host, inventory) {
  const listeners = new Set();
  const pending = new Set();
  let previous;
  let spools = new Map();

  function schedule(row) {
    if (!pending.size) queueMicrotask(flush);
    pending.add(row);
  }

  function flush() {
    const rows = [...pending];
    pending.clear();
    if (host.signal.aborted) return;
    const columns = Map.groupBy(rows.filter(row => !row.detail), row => row.id);
    const ids = [...columns.keys()];
    for (let i = 0; i < ids.length; i += 50) {
      const batch = ids.slice(i, i + 50);
      void read(batch.flatMap(id => columns.get(id)), {query: {ids: batch.join(',')}});
    }
    for (const row of rows) {
      if (row.detail) void read([row], {}, row.id);
    }
  }

  async function read(rows, params, id) {
    const operation = {
      id: id ? 'spoolman-job-detail' : 'spoolman-job-usage',
      method: 'GET', response: 'json', anonymous: false,
      path: `/api/v1/modules/${host.namespace}/job-usage${id ? '/' + encodeURIComponent(id) : ''}`,
    };
    for (const row of rows) row.request = operation;
    let report;
    try {
      report = await host.client.transport.call(operation, params, host.signal);
    } catch {
      // Show the error separately from a print with no recorded usage.
    }
    if (host.signal.aborted) return;
    for (const row of rows) {
      if (listeners.has(row) && row.request === operation) {
        row.update(report ? {usage: report.jobs[row.id], unit: report.usage_unit, spools} : {error: true});
      }
    }
  }

  const unsubscribe = inventory.subscribe(snapshot => {
    if (snapshot.loading || previous === snapshot.rows) return;
    previous = snapshot.rows;
    spools = new Map(snapshot.spools.map(spool => [spool.id, spool]));
    for (const row of listeners) schedule(row);
  });
  host.signal.addEventListener('abort', unsubscribe, {once: true});
  return (id, detail, update) => {
    const row = {id, detail, update};
    listeners.add(row);
    schedule(row);
    return () => {
      listeners.delete(row);
      pending.delete(row);
    };
  };
}

const length = new Intl.NumberFormat(undefined, {maximumFractionDigits: 2});
const weight = new Intl.NumberFormat(undefined, {minimumFractionDigits: 2, maximumFractionDigits: 2});

export function jobAmount({mm, grams}, unit) {
  if (unit === 'g' && grams > 0) return `${grams < 0.01 ? '< 0.01' : weight.format(grams)} g`;
  return `${mm > 0 && mm < 0.01 ? '< 0.01' : length.format(mm)} mm`;
}
