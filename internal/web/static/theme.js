// Loaded in the head without defer, so the page never flashes in the wrong theme.
(() => {
  const root = document.documentElement;
  root.classList.add('js');
  try {
    const theme = localStorage.getItem('theme');
    if (theme === 'light' || theme === 'dark') root.dataset.theme = theme;
    if (localStorage.getItem('rail') === '1') root.classList.add('rail');
  } catch {}
})();
