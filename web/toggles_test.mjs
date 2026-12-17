import assert from 'node:assert/strict';
import test from 'node:test';
import { autostartHTML, createHandback, handbackBannerHTML, handbackQuestion, machineWord, remoteBannerHTML, stepsHTML } from './toggles.js';

test('the banner offers to work without an unreachable host', () => {
  const offline = remoteBannerHTML({ role: 'client', host: 'Studio Mac', connected: false });
  assert.match(offline, /Can't reach <strong>Studio Mac<\/strong>/);
  assert.match(offline, /data-use-host="off"/);
  const online = remoteBannerHTML({ role: 'client', host: 'Studio Mac', connected: true });
  assert.match(online, /Using the accounts on <strong>Studio Mac<\/strong>/);
  assert.doesNotMatch(online, /data-use-host/);
  assert.equal(remoteBannerHTML(undefined), '');
});

test('a host not in use can be used again from the banner', () => {
  const local = remoteBannerHTML({ role: 'local', host: 'Studio <Mac>' }, 'linux');
  assert.match(local, /Paired with <strong>Studio &lt;Mac&gt;<\/strong>, using this computer's own accounts/);
  assert.match(local, /data-use-host="on"/);
  assert.equal(machineWord('darwin'), 'Mac');
});

test('handed back tools are announced until Switcher is set up again', () => {
  assert.equal(handbackBannerHTML(false), '');
  assert.match(handbackBannerHTML(true), /data-handback="off"/);
});

test('each tool says what happened to it', () => {
  const html = stepsHTML([
    { tool: 'codex', outcome: 'done', message: 'Codex selects "local".' },
    { tool: 'claude-desktop', outcome: 'failed', message: 'Desktop settings <changed>' },
  ]);
  assert.match(html, /class="is-done"[\s\S]*✓[\s\S]*<strong>Codex<\/strong> Codex selects &quot;local&quot;\./);
  assert.match(html, /class="is-failed"[\s\S]*✗[\s\S]*Claude Desktop<\/strong> Desktop settings &lt;changed&gt;/);
  assert.equal(stepsHTML([]), '');
});

function handbackAPI(initial) {
  const calls = [];
  let status = initial;
  const api = async (path, options = {}) => {
    calls.push([path, options.method || 'GET', options.body]);
    if (options.method === 'POST') {
      const on = JSON.parse(options.body).enabled;
      status = { handed_back: on, steps: [{ tool: 'claude-desktop', outcome: 'done', message: 'Claude Desktop\'s settings are restored.' },
        { tool: 'switcher', outcome: 'done', message: on ? 'Switcher no longer uses its accounts.' : 'Switcher uses its accounts again.' }] };
      return { handback: status };
    }
    return status;
  };
  return { api, calls };
}

test('handing back asks first and reports the steps', async () => {
  const { api, calls } = handbackAPI({ handed_back: false, steps: [] });
  let asked = 0;
  const changes = [];
  const card = createHandback({ api, confirm: async () => { asked++; return asked > 1; }, onChange: on => changes.push(on) });
  await card.load();
  assert.match(card.html(), /Before you remove Switcher/);
  assert.match(card.html(), /data-handback-switch[^>]*aria-label="Hand every tool back to its provider" (?!checked)/);

  assert.equal(await card.set(true), false, 'declining the question changes nothing');
  assert.equal(calls.filter(c => c[1] === 'POST').length, 0);

  assert.equal(await card.set(true), true);
  assert.deepEqual(calls.find(c => c[1] === 'POST'), ['/api/handback', 'POST', '{"enabled":true}']);
  assert.match(card.html(), /checked/);
  assert.match(card.html(), /Switcher no longer uses its accounts/);
  assert.match(card.html(), /until you restart it/);

  assert.equal(await card.set(false), true, 'setting up again asks too');
  assert.equal(asked, 3);
  assert.deepEqual(changes, [true, false]);
});

test('both questions say only this computer changes, never its host', () => {
  for (const on of [true, false]) {
    const q = handbackQuestion(on, { machine: 'computer', host: 'Studio' });
    assert.match(q.message, /^Only this computer's Switcher changes; Studio's Switcher stays as it is\./);
    assert.match(q.title, /this computer/);
    assert.match(q.message, on ? /removes its entry from Codex’s config\.toml/ : /puts its entry back in Codex’s config\.toml if/);
    assert.doesNotMatch(q.message, /OpenAI|previous provider|Codex (uses|gets|goes|selects)|Codex and Claude Desktop go/i);
  }
  assert.match(handbackQuestion(true, { machine: 'Mac', host: 'Studio' }).message, /stops using Studio's accounts/);
  assert.doesNotMatch(handbackQuestion(true, { machine: 'Mac' }).message, /Studio|undefined/);
});

test('the card names the host it leaves alone, escaped', async () => {
  const card = createHandback({ api: async () => ({ handed_back: false, steps: [] }), scope: () => ({ machine: 'Mac', host: '<b>Studio</b>' }) });
  await card.load();
  assert.match(card.html(), /Only this Mac's Switcher changes; &lt;b&gt;Studio&lt;\/b&gt;'s Switcher stays as it is/);
  assert.match(card.html(), /Hand back on this Mac/);
});

test('a refused hand-back shows why and stays off', async () => {
  const api = async (path, options = {}) => {
    if (options.method === 'POST') throw new Error("codex: Codex's config.toml changed outside Switcher; nothing was handed back");
    return { handed_back: false, steps: [] };
  };
  const card = createHandback({ api });
  await card.load();
  assert.equal(await card.set(true), false);
  assert.match(card.html(), /role="alert">codex: Codex&#39;s config.toml changed outside Switcher/);
  assert.doesNotMatch(card.html(), /aria-label="Hand every tool back to its provider" checked/);
});

test('an interrupted hand-back says how to finish it', async () => {
  const card = createHandback({ api: async () => ({ handed_back: true, incomplete: true, steps: [] }) });
  await card.load();
  assert.match(card.html(), /Stopped halfway/);
  assert.doesNotMatch(card.html(), /until you restart it/, 'no Desktop note when Desktop was not routed');
});

test('start at login shows only where Switcher manages it', () => {
  assert.equal(autostartHTML({ supported: false, message: 'On a Mac, Start at login is in the Switcher menu.' }), '');
  const on = autostartHTML({ supported: true, enabled: true, service: true });
  assert.match(on, /id="autostart"[^>]*checked/);
  assert.match(on, /switcher\.service/);
  assert.match(autostartHTML({ supported: true, enabled: true, tray: true, message: 'Switcher starts with your desktop session' }), /With your desktop session/);
});

test('hand-back shows the checked file and the limits of a damaged record', async () => {
  const status = { handed_back: true, codex_path: '/run/<local>/config.toml', steps: [] };
  const card = createHandback({ api: async () => status });
  await card.load();
  assert.match(card.html(), /\/run\/&lt;local&gt;\/config.toml/);
  assert.doesNotMatch(card.html(), /can remove Switcher/i);
  status.damaged = true;
  await card.load();
  assert.match(card.html(), /record could not be read/);
  assert.match(handbackQuestion(false, { damaged: true }).message, /may still hold/);
});

test('Accounts and Settings both confirm current damage and present the recovery result', async () => {
  for (const mounted of [false, true]) {
    for (const outcome of ['damaged', 'mismatch', 'reconnect', 'missing', 'signedOut']) {
      let status = { handed_back: true }, question;
      const notes = [];
      const message = { signedOut: 'Codex is signed out: sign it in again or set it up with Switcher.', damaged: "Codex may still hold a Switcher account's login.", mismatch: 'Switcher stays handed back. The record names A and this Switcher manages B.', reconnect: 'Hand-back is off. Codex was not reconnected.', missing: 'The recorded Codex directory is gone.' }[outcome];
      const api = async (_, options = {}) => {
        if (!options.method) return status;
        if (outcome === 'mismatch') throw Object.assign(new Error(message), { body: { handback: status } });
        status = { handed_back: false, steps: [{ tool: outcome === 'damaged' ? 'switcher' : 'codex',
          outcome: outcome === 'missing' ? 'skipped' : outcome === 'reconnect' ? 'failed' : 'done', message }] };
        return { handback: status, warning: outcome === 'reconnect' ? message : '', notice: outcome !== 'reconnect' ? message : '' };
      };
      const card = createHandback({ api, confirm: async q => { question = q; return true; }, toast: text => notes.push(text) });
      if (mounted) await card.load();
      status = { handed_back: true, damaged: outcome === 'damaged' };
      assert.equal(await card.set(false), outcome !== 'mismatch');
      if (outcome === 'damaged') assert.match(question.message, /may still hold/);
      assert.ok(notes.some(note => note.includes(message)), outcome);
    }
  }
});

test('a failed status check cannot authorize clearing an unknown record', async () => {
  let posts = 0;
  const notes = [];
  const card = createHandback({ api: async (_, options) => { if (options) posts++; throw new Error('Offline'); }, toast: note => notes.push(note) });
  assert.equal(await card.set(false), false);
  assert.equal(posts, 0);
  assert.deepEqual(notes, ['Offline']);
});

test('unverified hand-back warns before clearing and shows both Codex notices', async () => {
  const notice = "Codex may still hold a Switcher account's login. Codex was not reconnected. Available command: switcher setup codex";
  for (const settings of [false, true]) {
    let question, result;
    const card = createHandback({
      api: async (_, options) => options ? { handback: { handed_back: false }, notice } : { handed_back: true, unverified: true },
      confirm: q => { question = q; return true; },
      report: (_, text) => { result = text; },
    });
    if (settings) await card.load();
    await card.set(false);
    assert.equal(question.confirmLabel, 'Clear record');
    assert.match(question.message, /may still hold/);
    assert.doesNotMatch(question.message, /puts its entry back/);
    assert.equal(result, notice);
  }
});
