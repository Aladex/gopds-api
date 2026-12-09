/*
 * Startup code of the entry document.
 *
 * The site's Content-Security-Policy lets a script run only from a file of
 * this origin (script-src 'self'), so the two blocks that used to sit inline
 * in index.html live here. index.html loads this file as a blocking classic
 * script from the head: it has to run before the first paint, which a module
 * or deferred script does not. Keep it to what must happen that early.
 */

// Preload CSRF token to reduce request overhead
fetch('/api/csrf-token', { credentials: 'include' })
    .then(function (response) {
        return response.json();
    })
    .then(function (data) {
        window.__CSRF_TOKEN__ = data.csrf_token;
    })
    .catch(function (error) {
        console.error('Failed to preload CSRF:', error);
    });

// Prevent a flash of unstyled content
document.documentElement.className = 'no-js';
window.addEventListener('DOMContentLoaded', function () {
    document.documentElement.className = 'js loaded';
});
