<script>
  import SelectMenu from './select-menu.js';
  import { jobUsage, sectionRows, canCorrectSection, correctionNotice, correctionOptions, correctionError } from './job-usage-data.js';
  import { filamentMass, toolLabel } from './filament.js';
  import SpoolIcon from './spool-icon.js';
  let {host, inventory, jobId, compact = false} = $props();
  const t = (key) => host.t(key);
  const number = new Intl.NumberFormat(undefined, {maximumFractionDigits:2});
  let data = $state.raw({rows:[], spools:[], loading:true});
  $effect(() => inventory.subscribe((snapshot) => { data = snapshot; }));
  const lines = $derived(data.positionsError || !jobId ? [] : jobUsage(inventory.readJobIndex(data.rows), jobId));
  const isOpen = (entry) => ['needsReview','toBook','jobWaiting'].includes(entry.status);
  const settled = $derived(lines.filter((entry) => !isOpen(entry)));
  const sections = $derived(!compact && lines.some((entry) => entry.section > 1) ? sectionRows(lines) : []);
  let saving = $state(false);
  let failed = $state.raw();
  const options = $derived(compact ? [] : correctionOptions(data.spools));
  const unsettled = $derived(lines.length > settled.length || lines.some(({row}) =>
    row.pending_correction && row.pending_print?.job === jobId));
  const tools = $derived([...Map.groupBy(lines, (entry) => entry.tool)]);
  const spools = $derived([...new Set(settled.map((entry) => entry.spoolID).filter(Boolean))]);

  function amount(entries) {
    const weights = data.usageUnit === 'mm' ? [] : entries.map((entry) =>
      entry.grams > 0 ? entry.grams : entry.status === 'needsReview' ? filamentMass(entry.mm, spool(entry.spoolID)?.filament) : 0);
    const grams = weights.length > 0 && weights.every((value) => value > 0);
    const value = grams ? weights.reduce((sum, weight) => sum + weight, 0) :
      entries.reduce((sum, entry) => sum + entry.mm, 0);
    return value > 0 && value < 0.01 ? ('< 0.01 ' + (grams ? 'g' : 'mm')) : number.format(value) + (grams ? ' g' : ' mm');
  }

  function spool(id) {
    return data.spools.find((item) => item.id === id);
  }

  function spoolName(id) {
    return spool(id)?.filament?.name || (id ? String(id) : t('unassigned'));
  }

  async function changeSpool(entry, target) {
    if (saving) return;
    saving = true;
    failed = undefined;
    try {
      if (target) await inventory.correct(entry, target);
      else await inventory.save(entry.row, 0, true);
    } catch (error) {
      const row = data.rows.find((r) => r.device === entry.row.device && r.tool === entry.tool);
      if (!target || !row?.pending_correction) {
        failed = {job:entry.job, tool:entry.tool, section:entry.section, message:correctionError(error)};
      }
    } finally {
      saving = false;
    }
  }
</script>

{#if compact}
  <div class="job-cell">
    {#if settled.length}
      <strong>{amount(settled)}</strong>
      <div class="job-spools">
        {#each spools.slice(0,2) as id (id)}
          {@const filament = spool(id)?.filament}
          <span class="job-spool">
            {#if filament}<SpoolIcon {filament} {t} /><small aria-hidden="true">·</small>{/if}
            <small>{filament?.material || String(id)}</small>
          </span>
        {/each}
        {#if spools.length > 2}<small>+{spools.length - 2}</small>{/if}
      </div>
    {/if}
    {#if unsettled}<small class="open-label">{t('jobOpenUsage')}</small>{/if}
    {#if !lines.length}<span title={t(data.positionsError ? 'jobUsageUnavailable' : 'jobNoUsage')}>—</span>{/if}
  </div>
{:else}
  <section class="job-details" aria-label={t('jobFilamentUsage')}>
    {#if data.positionsError}
      <p>{t('jobUsageUnavailable')}</p>
    {:else if data.loading && !lines.length}
      <p role="status">{t('loading')}</p>
    {:else if !lines.length}
      <p>{t('jobNoUsage')}</p>
    {:else}
      <div class="job-summary">
        <h3>{t('jobFilamentUsage')}</h3>
        {#if settled.length}<div><small>{t('jobRecordedTotal')}</small><strong>{amount(settled)}</strong></div>{/if}
      </div>
      {#if sections.length}
        <div class="section-table">
          <table aria-label={t('jobFilamentUsage')}>
            <thead><tr>
              <th scope="col">{t('jobSection')}</th>
              {#each tools as [tool]}<th scope="col">{toolLabel(t, tool)}</th>{/each}
            </tr></thead>
            <tbody>
              {#each sections as section (section.number)}
                <tr>
                  <th scope="row">{section.number || t('jobAggregate')}</th>
                  {#each tools as [tool]}
                    <td>
                      {#each section.cells.get(tool) ?? [] as entry}
                        {@render usage(entry)}
                      {:else}
                        <small>—</small>
                      {/each}
                    </td>
                  {/each}
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {:else}
        <div class="job-tools">
          {#each tools as [tool, entries] (tool)}
            <section class="tool-group" aria-label={toolLabel(t, tool)}>
              <h4>{toolLabel(t, tool)}</h4>
              {#each entries as entry}
                {@render usage(entry)}
              {/each}
            </section>
          {/each}
        </div>
      {/if}
    {/if}
  </section>
{/if}

{#snippet usage(entry)}
  {@const assigned = spool(entry.spoolID)}
  {@const open = isOpen(entry)}
  {@const correction = canCorrectSection(lines, entry)}
  <div class="usage">
    <div class="spool-identity">
      {#if assigned}<SpoolIcon filament={assigned.filament} {t} />{/if}
      <div class="spool-meta">
        {#if correction && !entry.row.pending_correction}
          {#key entry}
            <SelectMenu compact label={t('spool') + ' · ' + toolLabel(t, entry.tool) + ' · ' + t('jobSection') + ' ' + entry.section}
              {options} value={entry.spoolID} placeholder={'#' + entry.spoolID} disabled={saving || data.connection !== 'ready'}
              onchange={(id) => changeSpool(entry, id)} />
          {/key}
          {#if assigned?.filament.material}<small>{assigned.filament.material}</small>{/if}
        {:else}
          <strong>{spoolName(entry.spoolID)}</strong>
          {#if assigned}<small>#{assigned.id}{assigned.filament?.material ? ' · ' + assigned.filament.material : ''}</small>{/if}
        {/if}
      </div>
    </div>
    <div class="tool-use">
      <strong>{amount([entry])}</strong>
      {#if !correction || !entry.row.pending_correction}
        <span class="status" class:open>{t(open ? entry.status : 'booking_' + entry.status)}</span>
      {/if}
    </div>
    {#if correction && entry.row.pending_correction}
      <div class="interrupted">
        <small role="alert">{correctionNotice(t, entry.row)}</small>
        <button type="button" disabled={saving} onclick={() => changeSpool(entry)}>{t('weightsCorrected')}</button>
      </div>
    {/if}
    {#if failed?.job === entry.job && failed.tool === entry.tool && failed.section === entry.section}
      <small class="open-label" role="alert">{t(failed.message)}</small>
    {/if}
  </div>
{/snippet}

<style>
  .job-cell { display:grid; gap:.2rem; text-align:start; min-width:6rem; max-width:13rem; }
  .job-cell > strong, .tool-use > strong, .job-summary strong { font-variant-numeric:tabular-nums; white-space:nowrap; }
  .job-spools, .job-spool { display:flex; gap:.35rem; align-items:center; min-width:0; }
  .job-spools { flex-wrap:wrap; }
  .job-spool small { white-space:nowrap; overflow:hidden; text-overflow:ellipsis; }
  small, p { opacity:.78; }
  .open-label { color:var(--warning-text,#edb871); }
  .job-details { display:grid; gap:.7rem; min-width:0; }
  h3, h4, p { margin:0; }
  .job-summary { display:flex; justify-content:space-between; align-items:center; flex-wrap:wrap; gap:.6rem 1rem;
    padding:.8rem 1rem; border:1px solid var(--border,#8884); border-radius:.65rem; background:var(--muted,#8881); }
  .job-summary > div { display:flex; align-items:baseline; gap:.55rem; }
  .job-summary strong { font-size:1.45rem; }
  .job-tools { display:grid; grid-template-columns:repeat(auto-fit,minmax(min(100%,21rem),1fr)); gap:.65rem; }
  .tool-group { min-width:0; border:1px solid var(--border,#8884); border-radius:.65rem; }
  .tool-group h4 { padding:.55rem .85rem; background:var(--muted,#8881); border-radius:.65rem .65rem 0 0;
    font-size:.85rem; }
  .section-table { overflow-x:auto; border:1px solid var(--border,#8884); border-radius:.65rem; }
  table { width:100%; border-collapse:collapse; text-align:start; }
  th, td { padding:.6rem .8rem; text-align:start; }
  th { font-size:.85rem; white-space:nowrap; background:var(--muted,#8881); }
  tbody tr, td .usage + .usage { border-top:1px solid var(--border,#8884); }
  td { vertical-align:top; min-width:14rem; }
  td .usage { display:grid; gap:.4rem; }
  td .usage + .usage { margin-top:.6rem; padding-top:.6rem; }
  td .tool-use { margin:0; justify-items:start; }
  .tool-group .usage { display:flex; flex-wrap:wrap; justify-content:space-between; gap:.45rem .9rem; align-items:center;
    padding:.75rem .85rem; border-top:1px solid var(--border,#8884); }
  .spool-identity { display:flex; align-items:center; gap:.55rem; min-width:0; }
  .spool-identity { --spool-icon-size:2rem; }
  .spool-meta, .tool-use { display:grid; gap:.18rem; min-width:0; }
  .spool-meta { flex:1; min-width:10rem; font-size:.9rem; }
  .spool-meta strong { overflow-wrap:anywhere; }
  .tool-use { justify-items:end; margin-inline-start:auto; }
  .status { background:var(--muted,#8882); border-radius:1rem; padding:.2rem .48rem; font-size:.75rem; }
  .interrupted { max-width:19rem; display:grid; justify-items:start; gap:.4rem; color:var(--warning-text,#edb871); }
  .interrupted button { border:1px solid var(--border,#8887); border-radius:.4rem; padding:.35rem .6rem;
    color:inherit; font:inherit; font-size:.85rem; background:transparent; cursor:pointer; }
  .status.open { color:var(--warning-text,#edb871); }
</style>
