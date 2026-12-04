// Exercise the shipped script without a renderer or network.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import { test } from 'node:test';

const script = readFileSync(new URL('./web_submit.js', import.meta.url), 'utf8');
const original = '/?after=earlier';
const chat = '/chat/fixture';
const id = 'a'.repeat(32);
const exact = `${chat}/turn/${id}`;
const prompt = '  fixture text  ';
const reply = (status, body = '') => ({ status, async text() { return body; } });

function start(result, { input = prompt, offer = reply(200, id), refuseHistory = false } = {}) {
  const calls = [];
  const field = { value: input, disabled: true, focus() {}, addEventListener() {} };
  const send = { disabled: true };
  const warnings = new Set();
  const status = { parentElement: { classList: { add: x => warnings.add(x), remove: x => warnings.delete(x) } } };
  const recovery = { hidden: true, focus() {} };
  let submit;
  const form = {
    dataset: { chat, offer: `${chat}/offer`, csrf: 'fixture', maxBytes: '16384' },
    classList: { add() {} },
    addEventListener(kind, handler) { assert.equal(kind, 'submit'); submit = handler; },
  };
  const location = { href: original, replace(href) { this.href = href; } };
  const elements = { '#compose': form, '#prompt': field, '#send': send, '#compose-status': status, '#check-turn': recovery };
  runInNewContext(script, {
    document: { querySelector: key => elements[key] }, location, TextEncoder, URLSearchParams,
    history: { replaceState(_, __, href) {
      if (refuseHistory) throw new Error('fixture history refusal');
      location.href = href;
    } },
    async fetch(url, init) {
      calls.push({ url, method: init.method, path: location.href, disabled: field.disabled, hidden: recovery.hidden, body: init.body.toString() });
      const response = url === `${chat}/offer` ? offer : result;
      if (response instanceof Error) throw response;
      return response;
    },
  });
  return { calls, field, send, warnings, status, recovery, location, click: () => submit({ preventDefault() {} }) };
}

for (const [code, message] of [
  [400, 'Commands are not available in the web UI; use the CLI'],
  [401, 'Sign in at /login'], [403, 'Invalid CSRF value'], [409, 'This offer cannot be used'],
  [413, 'Message is too large'], [422, 'The gateway refused this message'],
]) {
  test(`HTTP ${code} retains draft, reason and original URL`, async () => {
    const x = start(reply(code, `${message}\n`), { input: code === 400 ? '/memory' : prompt });
    const before = x.field.value;
    await x.click();
    assert.equal(x.location.href, original);
    assert.equal(x.recovery.hidden, true);
    assert.equal(x.field.value, before);
    assert.equal(x.field.disabled, false);
    assert.equal(x.send.disabled, false);
    assert.match(x.status.textContent, new RegExp(message));
    assert.doesNotMatch(x.status.textContent, /unconfirmed|do not resend/i);
    assert.equal(x.calls.length, 2);
  });
}

test('a lost refusal body still releases the draft', async () => {
  const x = start({ status: 422, async text() { throw new Error('fixture disconnect'); } });
  await x.click();
  assert.equal(x.location.href, original);
  assert.equal(x.recovery.hidden, true);
  assert.equal(x.field.disabled, false);
  assert.match(x.status.textContent, /refused/i);
});

for (const [name, result] of [
  ['network loss', new Error('fixture disconnect')], ['timeout', new Error('fixture timeout')],
  ['HTTP 408', reply(408)], ['HTTP 503', reply(503)], ['unexpected success status', reply(200)],
]) {
  test(`${name} preserves exact recovery and sends only once`, async () => {
    const x = start(result);
    await Promise.all([x.click(), x.click()]);
    await x.click();
    assert.equal(x.location.href, exact);
    assert.equal(x.recovery.href, exact);
    assert.equal(x.recovery.hidden, false);
    assert.equal(x.send.disabled, true);
    assert.match(x.status.textContent, /unconfirmed.*do not resend/i);
    assert.equal(x.warnings.has('warn'), true);
    assert.equal(x.calls.length, 2);
    assert.deepEqual(x.calls[1], {
      url: `${exact}/send`, method: 'POST', path: exact, disabled: true, hidden: false,
      body: new URLSearchParams({ csrf: 'fixture', prompt }).toString(),
    });
  });
}

test('HTTP 202 returns to the chat without a warning', async () => {
  const x = start(reply(202));
  await x.click();
  assert.equal(x.location.href, chat);
  assert.equal(x.warnings.size, 0);
  assert.equal(x.calls.length, 2);
});

for (const options of [{ offer: new Error('fixture lost offer') }, { refuseHistory: true }]) {
  test(`no send when ${options.offer ? 'offer is lost' : 'history refuses recovery'}`, async () => {
    const x = start(reply(202), options);
    await x.click();
    assert.equal(x.location.href, original);
    assert.equal(x.recovery.hidden, true);
    assert.equal(x.field.disabled, false);
    assert.match(x.status.textContent, /Nothing was sent/);
    assert.equal(x.calls.length, 1);
  });
}
