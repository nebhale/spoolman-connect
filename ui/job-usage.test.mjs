import test from 'node:test';
import assert from 'node:assert/strict';
import {bookedUsageGroups} from './booking-groups.js';
import {indexJobUsage, jobUsage} from './job-usage-data.js';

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
