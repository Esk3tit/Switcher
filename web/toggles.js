// Two switches that change what Switcher relies on, and Start at login:
//   - working without the paired host (the banner on the Accounts tab),
//   - handing every tool back to its provider (Settings → Tools),
//   - starting at login on Linux (Settings → General; the Mac's menu bar app
//     has its own).
const escape = value => String(value ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// machineWord is what this Switcher's computer is called.
export const machineWord = platform => platform === 'linux' ? 'computer' : 'Mac';

// remoteBannerHTML says whose accounts this Switcher uses. An unreachable
// host offers to work without it; a host not in use offers to use it again.
export function remoteBannerHTML(remote, platform, ownAccounts = 0) {
  const word = machineWord(platform);
  const host = `<strong>${escape(remote?.host)}</strong>`;
  if (remote?.role === 'local' && remote.away) {
    // The host stopped answering: this computer carries on with its own
    // accounts and goes back to the host by itself once it answers.
    return `
    <div class="remote-banner away">
      <span class="remote-banner-dot" aria-hidden="true"></span>
      <span>${ownAccounts
        ? `${host} isn’t answering, so this ${word} is using its own accounts. It goes back to ${host} by itself as soon as it answers.`
        : `${host} isn’t answering. This ${word} has no accounts of its own: add one to keep working. Switcher goes back to ${host} by itself as soon as it answers.`}</span>
      ${ownAccounts ? '' : '<button type="button" data-banner-add>Add account</button>'}
      <button type="button" data-use-host="on">Try ${escape(remote.host)} now</button>
    </div>`;
  }
  if (remote?.role === 'local') {
    return `
    <div class="remote-banner local">
      <span class="remote-banner-dot" aria-hidden="true"></span>
      <span>Paired with ${host}, using this ${word}'s own accounts.</span>
      <button type="button" data-use-host="on">Use ${escape(remote.host)} again</button>
    </div>`;
  }
  if (remote?.role !== 'client') return '';
  return `
    <div class="remote-banner ${remote.connected ? '' : 'offline'}">
      <span class="remote-banner-dot" aria-hidden="true"></span>
      <span>${remote.connected
        ? `Using the accounts on ${host}`
        : `Can't reach ${host}. If it stays away, this ${word} switches to its own accounts in a moment.`}</span>
      ${remote.connected ? '' : `<button type="button" data-use-host="off">Use this ${word}'s accounts now</button>`}
      <button type="button" data-open-settings>Settings</button>
    </div>`;
}

// handbackBannerHTML stays on the Accounts tab while the tools are handed back.
export function handbackBannerHTML(handedBack) {
  if (!handedBack) return '';
  return `
    <div class="remote-banner handback">
      <span class="remote-banner-dot" aria-hidden="true"></span>
      <span>Your tools are handed back to their providers. Switcher uses none of its accounts until you set it up again.</span>
      <button type="button" data-handback="off">Set up again</button>
    </div>`;
}

const STEP_MARKS = { done: '✓', unchanged: '·', skipped: '–', failed: '✗' };
const TOOL_NAMES = { 'claude-code': 'Claude Code', codex: 'Codex', 'codex-login': 'Codex login', 'claude-desktop': 'Claude Desktop',
  sharing: 'Sharing', host: 'Paired host', switcher: 'Switcher' };

export function stepsHTML(steps) {
  if (!steps?.length) return '';
  return `<ul class="handback-steps">${steps.map(s => `<li class="is-${escape(s.outcome)}">
      <span class="handback-mark" aria-hidden="true">${STEP_MARKS[s.outcome] || '·'}</span>
      <span><strong>${escape(TOOL_NAMES[s.tool] || s.tool)}</strong> ${escape(s.message)}</span>
    </li>`).join('')}</ul>`;
}

// handbackQuestion is what each direction of the switch asks. Either way it
// changes how this computer's tools are routed, and only this computer's:
// a paired host's Switcher stays as it is. The dialog escapes the text.
export function handbackQuestion(on, { machine = 'Mac', host = '', damaged = false } = {}) {
  const only = `Only this ${machine}'s Switcher changes${host ? `; ${host}'s Switcher stays as it is` : ''}.`;
  if (!on && damaged) {
    return { title: 'Clear the unreadable hand-back record?', confirmLabel: 'Clear record', danger: true,
      message: `${only} Switcher will use its accounts again without reconnecting Codex. Codex may still hold a Switcher account’s login.` };
  }
  return on
    ? { title: `Hand this ${machine}'s tools back to their providers?`, confirmLabel: 'Hand back', danger: true,
      message: `${only} Switcher removes its entry from Codex’s config.toml and restores Claude Desktop’s settings. This ${machine} stops sharing${host ? ` and stops using ${host}'s accounts` : ''}. Switcher then routes nothing and uses none of its accounts until you set it up again.` }
    : { title: `Set Switcher up again on this ${machine}?`, confirmLabel: 'Set up again',
      message: `${only} Switcher puts its entry back in Codex’s config.toml if it was in use before hand-back. It reconnects Claude Desktop if previously connected and uses its accounts again. Restart Claude Desktop afterwards.` };
}

// createHandback is the Settings card for handing the tools back. scope
// names this computer and its paired host, if any.
export function createHandback({ api, confirm = async () => true, toast = () => {}, onChange = () => {}, scope = () => ({ machine: 'Mac', host: '' }) }) {
  let view = null, status = null, busy = false, error = '';
  const post = body => api('/api/handback', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });

  async function load() {
    try {
      status = await api('/api/handback');
    } catch (e) {
      error = e.message || 'Could not load the hand-back status.';
    }
    render();
  }

  function html() {
    const on = !!status?.handed_back;
    const { machine, host } = scope();
    const sub = status?.damaged
      ? 'The hand-back record could not be read. Switcher uses none of its accounts. Turning hand-back off clears the record without reconnecting Codex.'
      : on ? 'Switcher uses none of its accounts. Nothing is routed, refreshed or switched.'
      : 'Before you remove Switcher: hand back your tools. This removes Switcher’s entry from Codex’s config.toml. Turning this off sets everything up again.';
    const only = `Only this ${machine}'s Switcher changes${host ? `; ${escape(host)}'s Switcher stays as it is` : ''}.`;
    return `<div class="settings-card handback-card">
      <div class="set-card-head"><h3>Hand back to the providers</h3><p class="settings-sub">${sub} ${only}</p></div>
      <div class="settings-row">
        <div><strong>Hand back on this ${machine}</strong><span class="dim">${status?.incomplete ? 'Stopped halfway' : on ? 'On' : 'Off'}</span></div>
        <label class="switch-wrap"><input type="checkbox" data-handback-switch aria-label="Hand every tool back to its provider" ${on ? 'checked' : ''} ${busy || !status ? 'disabled' : ''}><span class="switch-visual"></span></label>
      </div>
      ${busy ? `<p class="settings-sub" role="status">${on ? 'Setting Switcher up again…' : 'Handing your tools back…'}</p>` : ''}
      ${error ? `<p class="remote-error" role="alert">${escape(error)}</p>` : ''}
      ${status?.codex_path ? `<p class="settings-sub">Codex config.toml <code>${escape(status.codex_path)}</code></p>` : ''}
      ${stepsHTML(status?.steps)}
      ${on && status?.steps?.some(s => s.tool === 'claude-desktop' && s.outcome === 'done')
        ? '<p class="set-foot">Claude Desktop keeps running through Switcher, on its own login, until you restart it.</p>' : ''}
    </div>`;
  }

  function render() {
    if (view) view.innerHTML = html();
  }

  // set hands back (true) or sets Switcher up again (false).
  async function set(on) {
    if (busy) return false;
    if (!await confirm(handbackQuestion(on, { ...scope(), damaged: status?.damaged }))) {
      render();
      return false;
    }
    busy = true;
    error = '';
    render();
    try {
      const answer = await post({ enabled: on });
      status = answer.handback || status;
      if (answer.warning) error = answer.warning;
      toast(status?.already_off ? 'Hand-back was already off' : on ? 'Your tools are handed back' : 'Hand-back is off');
      return true;
    } catch (e) {
      error = e.message || 'That did not work.';
      return false;
    } finally {
      busy = false;
      await load();
      // A failed transition can also change the file or leave a partial hand-back.
      await onChange(!!status?.handed_back);
    }
  }

  function mount(root) {
    view = root;
    error = '';
    if (!root.dataset.handbackBound) {
      root.dataset.handbackBound = '1';
      root.addEventListener('change', event => {
        if (event.target.matches('[data-handback-switch]')) set(event.target.checked);
      });
    }
    render();
    load();
  }

  return { mount, html, load, set };
}

// autostartHTML is the Start at login card, for a Switcher that manages its
// own login items (Linux).
export function autostartHTML(autostart) {
  if (!autostart?.supported) return '';
  return `<div class="settings-card">
    <div class="set-card-head"><h3>Start at login</h3><p class="settings-sub">Runs Switcher when you log in, also over SSH, and shows the tray with your desktop.</p></div>
    <div class="settings-row">
      <div><strong>Start at login</strong><span class="dim">${autostart.service ? 'systemd user service switcher.service' : autostart.enabled ? 'With your desktop session' : 'Off'}</span></div>
      <label class="switch-wrap"><input type="checkbox" id="autostart" aria-label="Start Switcher at login" ${autostart.enabled ? 'checked' : ''}><span class="switch-visual"></span></label>
    </div>
    ${autostart.message ? `<p class="set-foot">${escape(autostart.message)}</p>` : ''}
  </div>`;
}
