/* Asks for a refresh once a response comes from another version of nps than
   the one that rendered the page; the server names its version in the
   X-NPS-Version header of every response. */
(function (window, $) {
    'use strict';
    var shown = false;
    $(document).ajaxComplete(function (event, xhr) {
        if (shown || !window.nps || !window.nps.version || !xhr || !xhr.getResponseHeader) return;
        var current = xhr.getResponseHeader('X-NPS-Version');
        if (!current || current === window.nps.version) return;
        shown = true;
        var bar = $('<div class="nps-version-notice alert alert-warning" role="alert" ' +
            'style="position:fixed;top:0;left:0;right:0;z-index:2000;margin:0;border-radius:0;text-align:center"></div>');
        bar.append($('<span langtag="info-newversion"></span>').text('The server has been updated to a new version. Refresh the page.'))
            .append(' ')
            .append($('<button type="button" class="btn btn-warning btn-xs" langtag="word-refresh"></button>').text('Refresh')
                .on('click', function () { window.location.reload(); }));
        $('body').append(bar);
        if ($.fn.setLang && window.languages && window.languages.content) $('body').setLang('.nps-version-notice');
    });
})(window, jQuery);
