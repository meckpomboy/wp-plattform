// Live log of a job. Output is untrusted, so it is only ever set as text.
const log = document.getElementById('joblog');
if (log && log.dataset.live) {
  const problem = document.getElementById('joberror');
  const poll = async () => {
    try {
      const res = await fetch(log.dataset.url, { redirect: 'error', cache: 'no-store' });
      if (!res.ok) throw new Error(res.status);
      log.textContent = await res.text();
      problem.hidden = true;
      // Reload once the state changes, so the page shows the new state.
      if (res.headers.get('X-Job-Status') !== log.dataset.live) return location.reload();
    } catch {
      problem.hidden = false;
    }
    setTimeout(poll, 1500);
  };
  setTimeout(poll, 1500);
}

const store = (key, value) => { try { localStorage.setItem(key, value); } catch {} };
const root = document.documentElement;

// Theme button: cycles system, light, dark. On the desktop a copy sits next to
// the action in the title row.
const template = document.querySelector('.themebtn');
const view = document.querySelector('.view');
if (template && view) {
  let head = view.querySelector(':scope > .actions') || view.querySelector(':scope > h1');
  if (head) {
    if (head.tagName === 'H1') {
      const row = document.createElement('div');
      row.className = 'actions';
      head.before(row);
      row.append(head);
      head = row;
    }
    const slot = document.createElement('div');
    slot.className = 'headact';
    const copy = template.cloneNode(true);
    copy.classList.add('desk');
    slot.append(copy);
    if (head.children.length > 1) slot.append(head.lastElementChild);
    head.append(slot);
  }
}
const modes = ['system', 'light', 'dark'];
const names = { system: 'System', light: 'Hell', dark: 'Dunkel' };
let theme = root.dataset.theme || 'system';
const buttons = document.querySelectorAll('.themebtn');
const showTheme = () => {
  if (theme === 'system') delete root.dataset.theme;
  else root.dataset.theme = theme;
  for (const b of buttons) {
    b.dataset.mode = theme;
    b.title = 'Farbschema: ' + names[theme];
    b.setAttribute('aria-label', b.title);
  }
};
showTheme();
for (const b of buttons) {
  b.addEventListener('click', () => {
    theme = modes[(modes.indexOf(theme) + 1) % modes.length];
    showTheme();
    store('theme', theme);
  });
}

// Narrow icon sidebar on the desktop, remembered per browser.
const rail = document.getElementById('railbtn');
if (rail) {
  const show = () => {
    const on = root.classList.contains('rail');
    rail.setAttribute('aria-pressed', on);
    rail.title = on ? 'Navigation ausklappen' : 'Navigation einklappen';
  };
  show();
  rail.addEventListener('click', () => {
    store('rail', root.classList.toggle('rail') ? '1' : '0');
    show();
  });
}

// On phones the sidebar opens as a sheet from the tab bar.
const more = document.getElementById('morebtn');
if (more) {
  const side = document.querySelector('.side');
  const open = (on) => {
    side.classList.toggle('open', on);
    more.setAttribute('aria-expanded', on);
  };
  more.addEventListener('click', () => open(!side.classList.contains('open')));
  addEventListener('keydown', (event) => { if (event.key === 'Escape') open(false); });
}

// Column names for tables that are stacked on narrow screens.
for (const table of document.querySelectorAll('table')) {
  const heads = [...table.querySelectorAll('thead th')].map((th) => th.textContent.trim());
  for (const row of table.querySelectorAll('tbody tr')) {
    [...row.cells].forEach((cell, i) => { if (heads[i]) cell.dataset.label = heads[i]; });
  }
}
