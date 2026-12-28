<script>
  import { hexColour, toolLabel } from './filament.js';
  import { jobAmount } from './job-usage.js';

  let { host, subscribe, jobId, detail = false } = $props();
  let data = $state.raw();
  const t = (key) => host.t(key);
  const usage = $derived(data?.usage);
  const spoolIDs = $derived(Object.keys(usage?.spools ?? {}));
  const date = new Intl.DateTimeFormat(undefined, {dateStyle:'short', timeStyle:'short'});
  const statuses = {
    booked: 'bookedFilter', to_book: 'toBook', waiting: 'pendingWaiting', needs_review: 'needsReview',
    confirmed: 'booking_confirmed', assumed: 'booking_assumed', reviewed: 'booking_reviewed',
  };
  const reasons = {
    offline: 'pendingOffline', timeout: 'pendingTimeout', local_save: 'pendingLocalSave',
    connection_interrupted: 'pendingConnectionInterrupted',
  };

  function spoolLabel(id) {
    const name = data.spools.get(Number(id))?.filament?.name;
    return `${name || t('spool')} #${id}`;
  }

  $effect(() => {
    data = undefined;
    return subscribe(jobId, detail, value => { data = value; });
  });
</script>

{#snippet swatch(id)}
  {@const hex = hexColour(usage.spools[id]) || hexColour(data.spools.get(Number(id))?.filament?.color_hex)}
  <span class="swatch" style:background-color={hex || 'transparent'} title={spoolLabel(id)}></span>
{/snippet}

{#if !data || data.error || !usage}
  {@const message = t(!data ? 'loading' : data.error ? 'jobUsageError' : 'jobUsageMissing')}
  <span class="muted" title={message}>{detail ? message : data?.error ? t('jobUnavailable') : data ? '—' : '…'}</span>
{:else if detail}
  <div class="summary">
    <strong>{jobAmount(usage, data.unit)}</strong>
    <span class:attention={usage.status !== 'booked'}>{t(statuses[usage.status])}</span>
  </div>
  {#if usage.legacy}<p class="muted">{t('jobLegacyHelp')}</p>{/if}
  <div class="bookings">
    <table>
      <thead>
        <tr>
          <th>{t('tool')}</th><th>{t('spool')}</th><th>{t('historyConsumption')}</th>
          <th>{t('historyStatus')}</th><th>{t('jobBookingDate')}</th>
        </tr>
      </thead>
      <tbody>
        {#each usage.entries as entry}
          <tr>
            <td>{toolLabel(t, entry.tool)}</td>
            <td>
              {#if entry.spool_id}
                {@render swatch(entry.spool_id)} {spoolLabel(entry.spool_id)}
              {:else}
                <span class="muted">{t('notAssigned')}</span>
              {/if}
            </td>
            <td>{jobAmount(entry, data.unit)}</td>
            <td class:attention={entry.state === 'to_book' || entry.state === 'needs_review'}>
              {t(statuses[entry.state] ?? 'needsReview')}
              {#if entry.reason}<small>{t(reasons[entry.reason] ?? 'pendingUnconfirmed')}</small>{/if}
              {#if entry.retried}<small>{t('bookingRetried')}</small>{/if}
            </td>
            <td class:undated={!entry.at}>{entry.at ? date.format(new Date(entry.at)) : '—'}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{:else}
  <span class="column">
    <strong>{jobAmount(usage, data.unit)}</strong>
    <span class="status" class:attention={usage.status !== 'booked'}>
      {#each spoolIDs.slice(0, 5) as id}
        {@render swatch(id)}
      {/each}
      {#if spoolIDs.length > 5}+{spoolIDs.length - 5}{/if}
      {t(statuses[usage.status])}
      {#if usage.legacy}<span class="muted" title={t('jobLegacyHelp')}>· {t('jobAggregate')}</span>{/if}
    </span>
  </span>
{/if}

<style>
  .column { display:inline-flex; flex-direction:column; gap:.15rem; font-size:.875rem; font-family:var(--font-sans, inherit); }
  .status, .summary { display:flex; align-items:center; gap:.3rem; }
  .status { font-size:.8rem; }
  .summary { gap:.75rem; margin-bottom:.85rem; flex-wrap:wrap; }
  .summary strong { font-size:1rem; }
  .muted, small { color:var(--muted-foreground, inherit); }
  .attention { color:var(--warning-text, #a34b08); }
  .swatch { display:inline-block; vertical-align:baseline; width:.72em; height:.72em; border-radius:.18em;
    box-shadow:inset 0 0 0 1px color-mix(in srgb,currentColor 25%,transparent); }
  .bookings { container-type:inline-size; overflow-x:auto; border-radius:.6rem; border:1px solid var(--border, #8884); }
  table { width:100%; border-collapse:collapse; text-align:start; font-size:.875rem; font-variant-numeric:tabular-nums; }
  th, td { text-align:start; padding:.6rem .85rem; }
  th { font-size:.8rem; background:color-mix(in srgb, currentColor 4%, transparent); }
  td { border-top:1px solid var(--border, #8884); }
  td:first-child, td:nth-child(3), td:last-child { white-space:nowrap; }
  small { display:block; margin-top:.15rem; }
  @container (max-width:42rem) {
    thead { position:absolute; clip-path:inset(50%); width:1px; height:1px; overflow:hidden; }
    table, tbody { display:block; }
    tr { display:grid; grid-template-columns:minmax(0,1fr) auto; gap:.2rem .5rem; padding:.75rem; }
    tr + tr { border-top:1px solid var(--border, #8884); }
    td { border:none; padding:0; overflow-wrap:anywhere; }
    td:nth-child(3) { grid-area:1/2; font-weight:600; }
    td:nth-child(2), td:nth-child(4), td:last-child { grid-column:1/-1; }
    td:first-child { white-space:normal; font-weight:600; }
    td:last-child { font-size:.78rem; color:var(--muted-foreground, inherit); }
    .undated { display:none; }
  }
</style>
