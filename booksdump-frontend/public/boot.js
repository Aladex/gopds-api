/*
 * Startup code of the entry document.
 *
 * The site's Content-Security-Policy lets a script run only from a file of
 * this origin (script-src 'self'), so the two blocks that used to sit inline
 * in index.html live here. index.html loads this file as a blocking classic
 * script from the head: it has to run before the first paint, which a module
 * or deferred script does not. Keep it to what must happen that early.
 */

// Calm must be settled before the application can ask for its room chunk.
(function () {
    var choice = null;
    var rememberedModel = false;
    try {
        var stored = window.localStorage.getItem('calm');
        if (stored === 'on' || stored === 'off') choice = stored;
        rememberedModel = window.localStorage.getItem('calm-model') === 'on';
    } catch {
        // A blocked store is no stored choice.
    }

    var slow = false;
    if (typeof window.matchMedia === 'function') {
        slow =
            window.matchMedia('(update: slow)').matches ||
            window.matchMedia('(update: none)').matches;
    }
    var agent = navigator.userAgent || '';
    var colourKindle = /Kindle Fire|Silk/i.test(agent);
    var reader =
        /PocketBook|Kobo|Tolino|reMarkable|Onyx|BOOX/i.test(agent) ||
        (/Kindle/i.test(agent) && !colourKindle);
    var calm = choice === null ? slow || reader || rememberedModel : choice === 'on';
    if (calm) {
        document.documentElement.setAttribute('data-calm', '');
    } else {
        document.documentElement.removeAttribute('data-calm');
    }
})();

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
