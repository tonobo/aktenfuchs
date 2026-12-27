// Runs before the first paint, as a file because the CSP forbids inline scripts.
(function () {
  var theme = 'system'
  try {
    theme = localStorage.getItem('af-theme') || 'system'
  } catch {
    // Blocked storage: follow the device.
  }
  var dark = theme === 'dark' || (theme !== 'light' && matchMedia('(prefers-color-scheme: dark)').matches)
  document.documentElement.dataset.theme = dark ? 'dark' : 'light'
})()
