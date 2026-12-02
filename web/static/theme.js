// Runs before the page paints so the saved theme never flashes.
try { var t = localStorage.getItem('relay-theme'); if (t) document.documentElement.dataset.theme = t; } catch (e) {}
