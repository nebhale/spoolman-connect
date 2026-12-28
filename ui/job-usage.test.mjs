import test from 'node:test';
import assert from 'node:assert/strict';
import {bookedUsageGroups} from './booking-groups.js';
import {indexJobUsage, jobUsage, sectionRows, canCorrectSection, historyCorrection, correctionOptions} from './job-usage-data.js';

import {filamentMass} from './filament.js';

const start = Date.parse('2026-12-26T11:46:00Z');
const at = (seconds) => new Date(start + seconds * 1000).toISOString();
const first = '0199e3a4-9c0e-7d42-8d25-6a1f0c3b7e94';
const second = '0199e3a4-9c0e-7d42-8d25-6a1f0c3b7e95';

test('Jobs groups booked, pending and open usage by Connect UUID alone', () => {
  const entry = {job:first, mm:300, grams:.9, spool_id:59, state:'confirmed'};
  const index = indexJobUsage([
    {device:'core', tool:'0', history:[entry, {...entry, mm:100, grams:.3}, {...entry, job:second, mm:900}],
      pending_print:{job:first}, pending_mm:100, pending_spool_id:59},
    {device:'core', tool:'2', open_prints:{id:{job:first, mm:40}}},
  ]);
  const result = jobUsage(index, first);
  assert.deepEqual(result.map(({tool,spoolID,status,mm})=>[tool,spoolID,status,mm]), [
    ['0',59,'confirmed',400],['0',59,'needsReview',100],['2',0,'toBook',40],
  ]);
  assert.equal(result[0].grams, 1.2);
  assert.equal(jobUsage(index, second)[0].mm,900);
});

test('Jobs never guesses a UUID for unresolved or legacy records', () => {
  const entry = {name:'Part.bgcode', mm:30, at:at(2), spool_id:59, state:'confirmed'};
  const index = indexJobUsage([{device:'core', tool:'0', history:[
    entry, {...entry, job:'7/1798285560000000000'}, {...entry, job:'7'}, {...entry, job:''},
  ]}]);
  assert.equal(index.size,0);
  assert.deepEqual(jobUsage(index, first),[]);
  assert.deepEqual(jobUsage(index, undefined),[]);
});

test('outside-print history groups close bookings without crossing a print, spool or time gap', () => {
  const row = {device:'core',tool:'0'};
  const sample = (time, extra = {}) => ({at:at(time), mm:20, spool_id:59, state:'confirmed', row, ...extra});
  const entries = [sample(500),sample(465),sample(447),sample(410),
    sample(400,{row:{device:'xl',tool:'0'}}),sample(390,{job:'known'}),sample(380),sample(340,{spool_id:60}),
    sample(330),sample(10),sample(9,{state:'assumed'})];
  const groups = bookedUsageGroups(entries);
  assert.deepEqual(groups.map(g=>g.length),[4,1,1,1,1,1,1,1]);
  assert.equal(groups[0].reduce((sum,item)=>sum+item.mm,0),80);
});

test('converts measured extrusion to grams only with a valid spool profile', () => {
  assert.equal(filamentMass(1000,{diameter:2,density:1}),Math.PI);
  assert.equal(filamentMass(1000,{diameter:2}),0);
});

test('each tool retains its own amounts across shared sections and repeated spools', () => {
  const booked = (section, spool_id, mm) => ({job:first, section, spool_id, mm, state:'confirmed'});
  const index = indexJobUsage([
    {tool:'0', history:[booked(3,9,1000), booked(1,5,3600), booked(2,9,400), booked(2,9,800)]},
    {tool:'1', history:[booked(1,12,800), booked(2,12,400), booked(3,12,1000)]},
    {tool:'2', history:[booked(2,17,500)]},
  ]);
  const lines = jobUsage(index, first);
  assert.equal(lines.reduce((total, entry) => total + entry.mm, 0), 8500);
  const rows = sectionRows(lines);
  assert.deepEqual(rows.map(({number}) => number), [1,2,3]);
  assert.deepEqual(rows.map(({cells}) => ['0','1','2'].map(id => cells.get(id)?.[0].mm)), [
    [3600,800,undefined], [1200,400,500], [1000,1000,undefined],
  ]);
});

test('measured, open and pending usage stay distinct from settled sections', () => {
  const lines = jobUsage(indexJobUsage([{tool:'0',
    history:[{job:first,section:1,spool_id:5,mm:10,state:'confirmed'}],
    pending_mm:15,pending_print:{job:first,section:2},pending_spool_id:5,
    measured:[{job:first,section:3,spool_id:5,mm:20}],
    open_prints:{key:{job:first,section:4,mm:25}},
  }]), first);
  assert.deepEqual(lines.map(({section,status,mm}) => [section,status,mm]), [
    [1,'confirmed',10], [2,'needsReview',15], [3,'jobWaiting',20], [4,'toBook',25],
  ]);
});

test('one correction includes confirmed and reviewed deductions without double counting a pending transfer', () => {
  const entry = {job:first, section:3, spool_id:9, state:'confirmed', mm:700, grams:2.1};
  const row = {device:'xl', tool:'0', version:7, history:[entry, {...entry,state:'reviewed',mm:300,grams:.9}]};
  const lines = jobUsage(indexJobUsage([row]), first);
  assert.equal(lines.length,1);
  const [correction] = lines;
  assert.equal(canCorrectSection(lines,correction),true);
  assert.equal(correction.mm, 1000);
  assert.equal(correction.grams, 3);
  assert.equal(correction.row.version, 7);
  assert.equal(correction.status,'reviewed');
  for (const phase of ['credit','debit']) {
    const pending = {...row,pending_mm:1000,pending_print:{job:first,section:3},
      pending_correction:{phase,from_spool_id:9,spool_id:5},pending_spool_id:phase === 'credit' ? 9 : 5};
    const review = jobUsage(indexJobUsage([pending]),first);
    assert.equal(review.reduce((sum,item) => sum + item.mm,0),1000);
    assert.equal(canCorrectSection(review,review[0]), true);
  }
});

test('only settled single-spool sections are correctable', () => {
  const entry = {job:first,section:3,spool_id:9,state:'confirmed',mm:1000};
  for (const changes of [
    {history:[{...entry,section:0}]},
    {history:[{...entry,state:'assumed'}]},
    {history:[entry,{...entry,spool_id:5}]},
    {pending_mm:1,pending_print:{job:second}},
    {active_section:{job:first,section:3}},
    {open_prints:{key:entry}},
    {measured:[entry]},
  ]) {
    const lines = jobUsage(indexJobUsage([{device:'xl',tool:'0',history:[entry],...changes}]),first);
    for (const line of lines) assert.equal(canCorrectSection(lines,line),false);
  }
});

test('history targets the same full section as Jobs across booking outcomes and filters', () => {
  const entry = {job:first, section:3, spool_id:9, mm:700, state:'confirmed'};
  const row = {device:'xl',tool:'0',version:7,history:[entry,{...entry,mm:300,state:'reviewed'},
    {...entry,section:2}, {...entry,job:second}]};
  const other = {...row,tool:'1',history:[{...entry,mm:25}]};
  const index = indexJobUsage([other,row]);
  const lines = jobUsage(index, first);
  const correction = historyCorrection(lines,{...entry,row});
  assert.equal(correction.mm,1000);
  assert.equal(correction.row,row);
  assert.equal(historyCorrection(lines,{...row.history[1],row}),correction);
  assert.equal(historyCorrection(lines,{...entry,row:other}).mm,25);
  assert.equal(historyCorrection(lines,{...entry,job:second,row}),undefined);
  assert.equal(historyCorrection(lines,{...entry,spool_id:10,row}),undefined);
  assert.equal(historyCorrection(lines,{...entry,section:0,row}),undefined);
  assert.equal(historyCorrection(lines,{...entry,row:{...row,device:'mini'}}),undefined);

  const open = {...row,open_prints:{key:{job:first,section:3,mm:50}}};
  const full = jobUsage(indexJobUsage([open]),first);
  assert.equal(historyCorrection(full,{...entry,row:open}),undefined);
  assert.equal(historyCorrection(full,{...entry,row:open,section:2}).mm,700);
});

test('spool choices keep identical labels distinct and omit archived inventory', () => {
  const roll = (id, archived=false) => ({id,archived,filament:{name:'Mint'}});
  assert.deepEqual(correctionOptions([roll(12),roll(1,true),roll(5)]),[
    {label:'Mint #5',value:5}, {label:'Mint #12',value:12},
  ]);
});
