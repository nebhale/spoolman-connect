import test from 'node:test';
import assert from 'node:assert/strict';
import {setImmediate} from 'node:timers/promises';
import {createJobUsage, jobAmount} from './job-usage.js';

function fixture(call) {
  const controller = new AbortController();
  const host = {namespace:'spools', client:{transport:{call}}, signal:controller.signal};
  let publish;
  const subscribe = createJobUsage(host, {
    subscribe(listener) {
      publish = listener;
      listener({rows:[], spools:[]});
      return () => { publish = null; };
    },
  });
  return {subscribe, refresh: () => publish({rows:[], spools:[]}), controller};
}

test('table and compact rows share a bounded summary read, separate from detail', async () => {
  const requests = [];
  const {subscribe} = fixture(async (operation, params) => {
    assert.equal(operation.method, 'GET');
    requests.push([operation.path, params.query?.ids.split(',')]);
    return {jobs:{a:{mm:0}}, usage_unit:'mm'};
  });
  const values = [];
  subscribe('a', false, value => values.push(value.usage));
  subscribe('a', false, value => values.push(value.usage));
  subscribe('a', true, value => values.push(value.usage));
  subscribe('missing', false, value => values.push(value.usage));
  for (let i = 0; i < 49; i++) subscribe(String(i), false, () => {});
  subscribe('removed', false, () => assert.fail('unmounted row'))();
  await setImmediate();
  assert.equal(requests.length, 3);
  assert.equal(requests[0][0], '/api/v1/modules/spools/job-usage');
  assert.equal(requests[0][1].length, 50);
  assert.deepEqual(requests[1][1], ['48']);
  assert.equal(requests[2][0], '/api/v1/modules/spools/job-usage/a');
  assert.deepEqual(values, [{mm:0}, {mm:0}, undefined, {mm:0}]);
});

test('a slow response cannot overwrite a refresh or update a removed row', async () => {
  const replies = [];
  const {subscribe, refresh, controller} = fixture(() => new Promise(resolve => replies.push(resolve)));
  const values = [];
  const stop = subscribe('a', false, value => values.push(value.usage.mm));
  await setImmediate();
  refresh();
  await setImmediate();
  replies[1]({jobs:{a:{mm:10}}});
  replies[0]({jobs:{a:{mm:5}}});
  await setImmediate();
  refresh();
  await setImmediate();
  stop();
  replies[2]({jobs:{a:{mm:15}}});
  await setImmediate();
  controller.abort();
  assert.deepEqual(values, [10]);
});

test('read failures are distinct from a missing job', async () => {
  const {subscribe} = fixture(async () => { throw new Error('offline'); });
  const values = [];
  subscribe('a', true, value => values.push(value));
  await setImmediate();
  assert.deepEqual(values, [{error:true}]);
});

test('display measured length if full weight is unavailable', () => {
  const entry = {mm:800, grams:2};
  assert.match(jobAmount(entry, 'g'), /^2[.,]00 g$/);
  assert.equal(jobAmount(entry, 'mm'), '800 mm');
  assert.equal(jobAmount({mm:800}, 'g'), '800 mm');
  assert.equal(jobAmount({mm:0}, 'g'), '0 mm');
  assert.equal(jobAmount({mm:0.001}, 'mm'), '< 0.01 mm');
});
