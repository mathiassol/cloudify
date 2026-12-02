(function () {
  try {
    var p = localStorage.getItem('cfy-theme');
    if (p === 'light' || p === 'dark') document.documentElement.setAttribute('data-theme', p);
  } catch (e) {}
})();
