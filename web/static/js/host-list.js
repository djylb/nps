/* The domain list: one card per host, its entries in the order the proxy
 * tries them, the entries it takes from wildcard hosts, and a hit tester.
 *
 * The page loads every entry at once (/index/hostlist, limit 0 = all,
 * sort=route) and filters, groups and pages the cards here; the server
 * computes the order (effective_rank, regex_rank), the kinds and the
 * warnings, this page only draws them. Inherited entries and the tester
 * come from /index/hostmatch, regular expressions move with /index/hostmove,
 * and a host stops or resumes inheriting a subtree entry with
 * /index/hostexclude.
 */
(function (window, $) {
    'use strict';

    var cfg = window.npsHostList;
    var FETCH_PARALLEL = 4;       // hostmatch requests at a time for inherited entries

    var all = [];                 // every entry, in route order
    var byId = {};
    var groups = [];              // [{host, rows}] in route order
    var query = '';
    var page = 1;
    var selecting = false, selected = {};
    var busy = false;             // a move or batch is being saved
    var inheritCache = {};        // host -> promise of inherited entries, dropped on each load
    var fetchQueue = [], fetchActive = 0;
    var openDetail = {};          // row id -> details shown
    var fullDetail = {};          // row id -> every setting shown, not only the non-default ones
    var filters = {client: '', status: '', state: ''};   // quick filters beside the search
    var live = null;              // the live refresh of the speeds and states
    var loadSerial = 0;           // counts loads: a live reply from before one is dropped
    var openReach = {};           // wildcard host -> list of reached domains shown
    var focusAfter = null;        // {id, part} to focus after a redraw

    var $cards = $('#hlCards');
    // the page size is the tables' setting under the old table's key 'host'
    var pg = npsList.pager('host', '#hlPager', function (p) {
        page = p;
        render();
        var top = document.getElementById('hostPage');
        if (top) top.scrollIntoView({block: 'start', behavior: calm() ? 'auto' : 'smooth'});
    });

    function t(key) {
        var c = window.languages && languages.content && languages.content[key.toLowerCase()];
        if (c && typeof c === 'object') c = c[languages.current] || c[languages['default']];
        return typeof c === 'string' ? c : key;
    }
    // tpl is a translated string with {name} values, filled again whenever
    // the strings arrive or the language changes.
    function tpl(key, args) {
        return '<span data-tpl="' + key + '" data-args="' + esc(JSON.stringify(args || {})) + '"></span>';
    }
    function fillTpl() {
        $('#hostPage [data-tpl]').each(function () {
            var text = t(this.getAttribute('data-tpl')), args = JSON.parse(this.getAttribute('data-args') || '{}');
            Object.keys(args).forEach(function (k) { text = text.split('{' + k + '}').join(args[k]); });
            this.textContent = text;
        });
    }
    window.internationalized = function () { fillTpl(); if (pg) pg.redraw(); };
    function esc(s) { return escapeHtml(s == null ? '' : s); }
    // stored decodes a setting the form handler saved HTML-escaped, as the
    // proxy decodes it before use, so the detail shows what takes effect
    var decoder = document.createElement('textarea');
    function stored(s) { decoder.innerHTML = s == null ? '' : s; return decoder.value; }
    function lang(sel) { if ($.fn.setLang) $('body').setLang(sel); }
    function normHost(h) { return String(h || '').trim().toLowerCase().replace(/\.$/, ''); }
    function calm() { return window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches; }

    // hostURL links a host the way visitors reach it: over https unless the
    // host is http only or the https proxy is off, on the access port, left
    // out when it is the default port of the scheme.
    function hostURL(row) {
        var https = row.Scheme === 'https' || (row.Scheme !== 'http' && cfg.httpsEnabled);
        var port = https ? cfg.httpsPort : cfg.httpPort;
        var omit = !port || (https ? port === 443 : port === 80);
        return (https ? 'https://' : 'http://') + row.Host + (omit ? '' : ':' + port) + linkPath(row.Location);
    }
    // linkPath: prefix locations as written, "^~ /p" and "= /p" by their
    // path, regular expressions (no single path) by the site root.
    function linkPath(loc) {
        loc = (loc || '').trim();
        if (!loc || loc.charAt(0) === '~') return '/';
        var m = /^(\^~|=)\s*(.*)$/.exec(loc);
        if (m) loc = m[2];
        return loc.charAt(0) === '/' ? loc : '/';
    }

    // kindChip is how an entry matches; the path is shown without its
    // modifier, which the chip names.
    function kindChip(kind, loc) {
        var fold = kind === 'regex' && /^~\*/.test((loc || '').trim());
        var label = {exact: 'word-loc-exact', prefix: 'word-loc-prefix', regex: 'word-loc-regex', invalid: 'word-loc-invalid', duplicate: 'word-loc-duplicate', other: 'word-loc-other'}[kind];
        var cls = 'hl-kind hl-kind-' + (kind || 'prefix');
        if (kind === 'prefix_noregex') return '<span class="' + cls + '" langtitle="word-loc-prefix_noregex">^~</span>';
        if (fold) return '<span class="' + cls + '" langtitle="word-loc-regex_fold"><span langtag="word-loc-regex"></span> i</span>';
        return '<span class="' + cls + '"><span langtag="' + (label || 'word-loc-prefix') + '"></span></span>';
    }
    function pathOf(loc) {
        loc = String(loc || '').trim();
        var m = /^(\^~|~\*|~|=)\s*([\s\S]*)$/.exec(loc);
        return (m ? m[2] : loc) || '/';
    }
    function warnLines(list) {
        return (list || []).map(function (w) {
            return '<p class="hl-warn"><i class="fa fa-exclamation-triangle" aria-hidden="true"></i> <span langtag="word-' + 'warn-' + esc(w.reason) + '"></span>'
                + ' <span class="hl-muted">#' + esc(w.other) + (w.witness ? ' · <code>' + esc(w.witness) + '</code>' : '') + '</span></p>';
        }).join('');
    }

    /* ---------- data ---------- */

    // actions on the list reload the entries in place
    window.npsRefresh = function () { load(true); };
    function load(keepPage) {
        var data = {offset: 0, limit: 0, sort: 'route', order: 'asc', search: ''};
        if (cfg.clientScoped) data.client_id = cfg.clientId;
        $cards.attr('aria-busy', 'true');
        loadSerial++;
        return $.post(cfg.base + '/index/hostlist', data, null, 'json').done(function (res) {
            all = (res && res.rows) || [];
            byId = {};
            all.forEach(function (r) { byId[r.Id] = r; });
            groups = [];
            var index = {};
            all.forEach(function (r) {
                var h = normHost(r.Host);
                if (!index[h]) { index[h] = {host: h, name: r.Host, rows: []}; groups.push(index[h]); }
                index[h].rows.push(r);
            });
            inheritCache = {};
            Object.keys(selected).forEach(function (id) { if (!byId[id]) delete selected[id]; });
            if (!keepPage) page = 1;
            drawClientFilter();
            render();
        }).fail(function () {
            $cards.html('<p class="hl-empty text-danger" langtag="word-loadfail"></p>');
            lang('#hlCards');
        }).always(function () { $cards.removeAttr('aria-busy'); });
    }

    function matches(r, q) {
        return [r.Host, r.Location, r.Target && r.Target.TargetStr, r.Remark, r.PathTemplate, r.Id,
            r.Client && r.Client.Id, r.Client && r.Client.Remark].some(function (v) {
            return v != null && String(v).toLowerCase().indexOf(q) >= 0;
        });
    }

    function filtersActive() { return !!(filters.client || filters.status || filters.state); }
    function passes(r) {
        if (filters.client && String(r.Client && r.Client.Id) !== filters.client) return false;
        var online = !!(r.Client && r.Client.IsConnect);
        if (filters.status && (filters.status === 'online') !== online) return false;
        if (filters.state && (filters.state === 'enabled') !== !r.IsClose) return false;
        return true;
    }

    // visibleGroups: the entries that pass the filters; a host that matches
    // the search keeps all of those, otherwise only the matching ones.
    function visibleGroups() {
        var q = query.trim().toLowerCase(), out = [];
        groups.forEach(function (g) {
            var rows = filtersActive() ? g.rows.filter(passes) : g.rows;
            if (q && g.host.indexOf(q) < 0) rows = rows.filter(function (r) { return matches(r, q); });
            if (rows.length) out.push({group: g, rows: rows});
        });
        return out;
    }

    // drawClientFilter lists the clients that own an entry; a client that is
    // gone from the data drops out of the filter.
    function drawClientFilter() {
        var seen = {}, opts = [];
        all.forEach(function (r) {
            var c = r.Client;
            if (!c || seen[c.Id]) return;
            seen[c.Id] = true;
            opts.push({id: String(c.Id), text: '#' + c.Id + (c.Remark ? ' ' + c.Remark : '')});
        });
        if (filters.client && !seen[filters.client]) filters.client = '';
        var sel = $('#hlFilterClient');
        sel.html('<option value="" langtag="info-filterclient"></option>' + opts.map(function (o) {
            return '<option value="' + esc(o.id) + '">' + esc(o.text) + '</option>';
        }).join('')).val(filters.client).prop('hidden', cfg.clientScoped || opts.length < 2);
        lang('#hlFilterClient');
        drawFilterState();
    }

    /* ---------- drawing ---------- */

    function render() {
        var vis = visibleGroups(), routes = 0;
        vis.forEach(function (v) { routes += v.rows.length; });
        $('#hlSummary').html(tpl('info-hostsummary', {hosts: vis.length, routes: routes}));
        var pages = pg.pages(vis.length);
        if (page > pages) page = pages;
        var shown = pg.slice(vis, page);
        if (!vis.length) {
            $cards.html('<div class="hl-empty"><p langtag="' + (all.length ? 'info-nomatch' : 'info-nohosts') + '"></p>'
                + (all.length ? '' : '<a class="nps-btn nps-btn-primary" href="' + esc(cfg.addURL) + '"><i class="fa fa-plus" aria-hidden="true"></i><span langtag="word-add"></span></a>') + '</div>');
        } else {
            $cards.html(shown.map(function (v) { return card(v.group, v.rows); }).join(''));
        }
        pg.draw(page, vis.length);
        updateBatch();
        lang('#hostPage');
        fillTpl();
        shown.forEach(function (v) {
            inherited(v.group.name).then(function (list) { drawInherited(v.group.host, list); });
        });
        if (focusAfter) {
            var el = $cards.find('.hl-row[data-id="' + focusAfter.id + '"] [data-focus="' + focusAfter.part + '"]').filter(':visible:enabled').get(0)
                || $cards.find('.hl-row[data-id="' + focusAfter.id + '"] .hl-more').get(0);
            if (el) el.focus({preventScroll: true});
            focusAfter = null;
        }
    }

    // regexPeers are the host's regular expressions in their order: all of
    // them, whatever the search shows.
    function regexPeers(g) {
        return g.rows.filter(function (r) { return r.location_kind === 'regex'; });
    }
    function canDrag(g) {
        return !cfg.clientScoped && !query.trim() && !filtersActive() && regexPeers(g).length > 1;
    }

    // reach is the subtree entries of a wildcard host and the distinct
    // stored domains they reach.
    function reach(g) {
        var subs = g.rows.filter(function (r) { return r.Subtree; }), hosts = [];
        subs.forEach(function (r) { (r.inherited_hosts || []).forEach(function (h) { if (hosts.indexOf(h) < 0) hosts.push(h); }); });
        return {rows: subs, hosts: hosts};
    }
    function hostCodes(list) {
        return list.map(function (h) { return '<code>' + esc(h) + '</code>'; }).join(' ');
    }
    // reachPanel lists, per subtree entry of a wildcard host, the domains it
    // reaches, those with an entry of their own for its path, and those
    // left out, which can be put back.
    function reachPanel(g, rc) {
        return '<div class="hl-reach" id="hl-reach-' + esc(g.host.replace(/[^a-z0-9]/g, '_')) + '"><ol class="hl-rows">' + rc.rows.map(function (r) {
            var parts = [];
            parts.push('<p><span class="hl-muted" langtag="word-reaches"></span> ' + ((r.inherited_hosts || []).length ? hostCodes(r.inherited_hosts) : '<span class="hl-muted" langtag="info-reachnone"></span>') + '</p>');
            if ((r.overriding_hosts || []).length) parts.push('<p><span class="hl-muted" langtag="word-reachown"></span> ' + hostCodes(r.overriding_hosts) + '</p>');
            if ((r.SubtreeExclude || []).length) parts.push('<p><span class="hl-muted" langtag="word-reachexcluded"></span> ' + r.SubtreeExclude.map(function (h) {
                return '<span class="hl-excl"><code>' + esc(h) + '</code><button type="button" class="hl-link hl-include" data-id="' + r.Id + '" data-host="' + esc(h) + '"><span langtag="word-reinherit"></span></button></span>';
            }).join(' ') + '</p>');
            return '<li class="hl-row hl-reach-row"><span class="hl-lead"><span class="hl-rank" aria-hidden="true">#' + r.Id + '</span></span><div class="hl-main"><div class="hl-route">'
                + kindChip(r.location_kind, r.Location) + '<code class="hl-path">' + esc(pathOf(r.Location)) + '</code></div>' + parts.join('') + '</div></li>';
        }).join('') + '</ol></div>';
    }

    // hostName is the name of a host, a link to the site unless it is a wildcard.
    function hostName(g, schemes) {
        if (g.host.charAt(0) === '*') return '<span class="hl-host">' + esc(g.name) + '</span>';
        return '<a class="hl-host" href="' + esc(hostURL({Host: g.name, Scheme: schemes.length === 1 ? schemes[0] : 'all', Location: '/'})) + '" target="_blank" rel="noopener">' + esc(g.name) + '</a>';
    }
    // schemeChips names the schemes a host is limited to; "all" says nothing.
    function schemeChips(schemes) {
        return schemes.filter(function (s) { return s !== 'all'; }).map(function (s) { return '<span class="hl-chip"><span langtag="word-' + esc(s) + '"></span></span>'; }).join('');
    }

    // card draws a host: a header (name, chips, actions) and a row for each
    // route. A host with one route is compact: the route sits right under
    // the name, with no divider.
    function card(g, rows) {
        var schemes = [];
        g.rows.forEach(function (r) { if (schemes.indexOf(r.Scheme) < 0) schemes.push(r.Scheme); });
        var rc = reach(g);
        var compact = g.rows.length === 1 && !rc.rows.length;
        var attrs = ' data-host="' + esc(g.host) + '" aria-label="' + esc(g.name) + '"';
        var reachId = 'hl-reach-' + g.host.replace(/[^a-z0-9]/g, '_');
        var drag = canDrag(g);
        return '<section class="hl-card' + (compact ? ' hl-card-single' : '') + '"' + attrs + '>'
            + '<header class="hl-card-head"><div class="hl-card-title">' + hostName(g, schemes) + schemeChips(schemes)
            + (rc.rows.length ? '<button type="button" class="hl-chip hl-chip-accent hl-chip-btn hl-reach-toggle" data-host="' + esc(g.host) + '" aria-expanded="' + !!openReach[g.host] + '" aria-controls="' + esc(reachId) + '"><i class="fa fa-sitemap" aria-hidden="true"></i>' + tpl('info-appliesto', {n: rc.hosts.length}) + '</button>' : '')
            + '<span class="hl-inh-chips" data-host="' + esc(g.host) + '"></span>'
            + '</div><div class="hl-card-actions">'
            + '<a class="hl-act" href="' + esc(cfg.addURL + '&host=' + encodeURIComponent(g.name)) + '" langtitle="word-addroute"><i class="fa fa-plus" aria-hidden="true"></i><span class="sr-only" langtag="word-addroute"></span></a>'
            + '<button type="button" class="hl-act hl-test-host" data-host="' + esc(g.name) + '" langtitle="word-hittestrun"><i class="fa fa-crosshairs" aria-hidden="true"></i><span class="sr-only" langtag="word-hittestrun"></span></button>'
            + '</div></header><ol class="hl-rows">'
            + rows.map(function (r) { return row(g, r, drag, compact); }).join('')
            + '</ol>' + (rc.rows.length && openReach[g.host] ? reachPanel(g, rc) : '')
            + '<div class="hl-inherited" data-host="' + esc(g.host) + '"></div></section>';
    }

    // speedOf is what an entry carries now, up and down.
    function speedOf(r) { return (Number(r.UploadRate) || 0) + (Number(r.DownloadRate) || 0); }

    // liveStats is the fixed-width column of the live speed and connections
    // (data-hl values are patched in place); idle shows a faint dash.
    function isIdle(r) { return !speedOf(r) && !(Number(r.NowConn) || 0); }
    function liveStats(r) {
        return '<span class="hl-stats' + (isIdle(r) ? ' hl-idle' : '') + '">'
            + '<span class="hl-live" data-hl="speed" langtitle="word-speed"><i class="fa fa-exchange-alt fa-rotate-90" aria-hidden="true"></i><span class="v">' + changeunit(speedOf(r)) + '/s</span></span>'
            + '<span class="hl-live" data-hl="conn" langtitle="word-nowconn"><i class="fa fa-plug" aria-hidden="true"></i><span class="v">' + esc(r.NowConn || 0) + '</span></span>'
            + '<span class="hl-stats-none" aria-hidden="true">—</span></span>';
    }

    // row draws one entry; the rank shows only for a host with several.
    // compact: the only route of its host, its meta shares the route line.
    function row(g, r, drag, compact) {
        var peers = regexPeers(g), at = peers.indexOf(r);
        var regex = r.location_kind === 'regex';
        var on = !r.IsClose;
        var client = r.Client || {};
        var multi = g.rows.length > 1;
        var meta = [];
        if (r.PathTemplate) meta.push('<span><span langtag="word-pathrewrite"></span> <code>' + esc(r.PathTemplate) + '</code></span>');
        if (regex && r.Priority) meta.push('<span><span langtag="word-priority"></span> ' + esc(r.Priority) + '</span>');
        if (r.Remark) meta.push('<span>' + esc(r.Remark) + '</span>');
        meta.push('<span class="hl-client"><span class="hl-dot' + (client.IsConnect ? ' hl-dot-on' : '') + '" aria-hidden="true"></span>'
            + '<span class="hl-ontext sr-only" langtag="word-online"></span>'
            + (cfg.clientScoped ? '' : '#' + esc(client.Id) + (client.Remark ? ' ' + esc(client.Remark) : ''))
            + '<span class="hl-offtext" langtag="word-offline"></span></span>');
        var cls = 'hl-row' + (on ? '' : ' hl-off') + (client.IsConnect ? '' : ' hl-offline') + (selected[r.Id] ? ' hl-selected' : '')
            + (compact ? ' hl-row-single' : '') + (multi ? '' : ' hl-nolead');
        return '<li class="' + cls + '" data-id="' + r.Id + '" tabindex="0">'
            + (selecting ? '<label class="hl-check"><input type="checkbox" data-select="' + r.Id + '"' + (selected[r.Id] ? ' checked' : '') + '><span class="sr-only">#' + r.Id + '</span></label>' : '')
            + (multi ? '<span class="hl-lead">' + (regex && drag && !selecting ? '<button type="button" class="hl-grip" data-focus="grip" langtitle="word-movgrip"><i class="fa fa-grip-vertical" aria-hidden="true"></i><span class="sr-only" langtag="word-movgrip"></span></button>' : '')
                + '<span class="hl-rank" aria-hidden="true">' + esc(r.effective_rank || '') + '</span></span>' : '')
            + '<div class="hl-main"><div class="hl-route">' + kindChip(r.location_kind, r.Location)
            + '<code class="hl-path">' + esc(pathOf(r.Location)) + '</code>'
            + '<span class="hl-arrow" aria-hidden="true">→</span><code class="hl-target">' + esc(r.Target && r.Target.TargetStr) + '</code></div>'
            + '<div class="hl-meta">' + meta.join('<span aria-hidden="true">·</span>') + '</div>'
            + warnLines(r.route_warnings)
            + '<div class="hl-detail-wrap">' + (openDetail[r.Id] ? detailBlock(r) : '') + '</div>'
            + '</div><div class="hl-ctrl">' + liveStats(r)
            + npsList.switchHtml(on, {'data-toggle': r.Id})
            + '<a class="nps-btn nps-btn-icon hl-edit" href="' + cfg.base + '/index/edithost?id=' + r.Id + '" langtitle="word-edit"><i class="fa fa-edit" aria-hidden="true"></i><span class="sr-only" langtag="word-edit"></span></a>'
            + '<button type="button" class="nps-btn nps-btn-icon hl-more" data-focus="more" aria-haspopup="menu" aria-expanded="false" data-menu="' + r.Id + '" langtitle="word-more"><i class="fa fa-ellipsis-h" aria-hidden="true"></i><span class="sr-only" langtag="word-more"></span></button>'
            + '</div>' + (regex ? '<span hidden data-up="' + (at > 0 ? 1 : 0) + '" data-down="' + (at >= 0 && at < peers.length - 1 || cfg.clientScoped ? 1 : 0) + '"></span>' : '')
            + '</li>';
    }

    /* ---------- details of an entry ---------- */

    var item = detailItem;
    function yesNo(v) { return '<span langtag="word-' + v + '"></span>'; }
    function limitText(v) { v = Number(v) || 0; return v ? v + ' KB/s' : '<span langtag="word-unlimitedrate"></span>'; }
    function timeSet(v) { return !!v && String(v).indexOf('0001-01-01') !== 0; }
    // liveVal marks a detail value the live refresh patches in place
    function liveVal(key, html) { return '<span data-hl="' + key + '">' + html + '</span>'; }

    // detail is the sections of an entry: the usage and the settings that
    // differ from the default, or with full every setting.
    function detail(r, full) {
        var f = r.Flow || {}, c = (r.Client && r.Client.Cnf) || {}, tg = r.Target || {};
        var actual = r.ActualFlow != null ? r.ActualFlow : actualFlow(f), remain = r.FlowRemain != null ? r.FlowRemain : flowRemain(f);
        var usage = item('word-speed', liveVal('speed', changeunit(speedOf(r)) + '/s'))
            + item('word-inletflow', liveVal('inlet', changeunit(f.InletFlow)))
            + item('word-exportflow', liveVal('export', changeunit(f.ExportFlow)))
            + item('word-actualflow', liveVal('actual', changeunit(actual)))
            + (full || f.FlowLimit ? item('word-flowlimit', f.FlowLimit ? f.FlowLimit + ' MB' : '<span langtag="word-false"></span>') : '')
            + (f.FlowLimit ? item('word-flowremain', liveVal('remain', changeunit(remain))) : '')
            + (full || timeSet(f.TimeLimit) ? item('word-timelimit', timeLimitText(f.TimeLimit)) : '')
            + (full || r.MaxConn > 0 ? item('word-maxconnections', esc(Number(r.MaxConn) || 0)) : '')
            + item('word-nowconn', liveVal('conn', esc(r.NowConn || 0)))
            + (full || r.UploadLimit > 0 ? item('word-uploadlimit', limitText(r.UploadLimit)) : '')
            + (full || r.DownloadLimit > 0 ? item('word-downloadlimit', limitText(r.DownloadLimit)) : '');
        var transport = (full || c.Crypt ? item('word-crypt', '<span langtag="word-' + c.Crypt + '"></span>') : '')
            + (full || c.Compress ? item('word-compress', '<span langtag="word-' + c.Compress + '"></span>') : '')
            + (full || tg.LocalProxy ? item('word-proxytolocal', '<span langtag="word-' + (tg.LocalProxy ? 'yes' : 'no') + '"></span>') : '')
            + (full || tg.ProxyProtocol > 0 ? item('word-proxyprotocoltitle', '<span langtag="word-' + 'proxyprotocolv' + esc(tg.ProxyProtocol) + '"></span>') : '')
            + (full || r.TargetIsHttps ? item('word-targettype', (r.TargetIsHttps ? 'HTTPS' : 'HTTP')) : '');
        var tls = (full || r.AutoHttps ? item('word-autohttps', yesNo(r.AutoHttps)) : '')
            + (full || r.HttpsJustProxy ? item('word-httpsjustproxytitle', yesNo(r.HttpsJustProxy)) : '')
            + (full || r.TlsOffload ? item('word-tlsoffloadtitle', yesNo(r.TlsOffload)) : '')
            + (full || r.AutoSSL ? item('word-autossl', yesNo(r.AutoSSL)) : '');
        var routing = (full || r.AutoCORS ? item('word-autocors', yesNo(r.AutoCORS)) : '')
            + (full || r.CompatMode ? item('word-compatmode', yesNo(r.CompatMode)) : '')
            + (r.HostChange ? item('word-requesthost', '<code>' + esc(stored(r.HostChange)) + '</code>') : '')
            + (r.HeaderChange ? item('word-requestheader', '<code class="hl-pre">' + esc(stored(r.HeaderChange)) + '</code>') : '')
            + (r.RespHeaderChange ? item('word-responseheader', '<code class="hl-pre">' + esc(stored(r.RespHeaderChange)) + '</code>') : '')
            + (r.RedirectURL ? item('word-redirecturl', '<code>' + esc(stored(r.RedirectURL)) + '</code>') : '');
        var lists = (r.BlackIpList || []).length || (r.WhiteIpList || []).length;
        var access = (full || lists ? accessListDetail(r) : (r.RegisteredOnly ? item('word-registeredonly', yesNo('yes')) : ''))
            + (c.U || c.P ? item('word-basicusername', esc(c.U)) + item('word-basicpassword', esc(c.P)) : '')
            + (r.UserAuth && r.UserAuth.Content ? item('word-auth', '<code class="hl-pre">' + esc(r.UserAuth.Content) + '</code>') : '');
        var sec = detailSection;
        return '<p class="hl-muted">ID ' + r.Id + (r.Client ? ' · <span langtag="word-clientid"></span> ' + esc(r.Client.Id) + ' · <code>' + esc(r.Client.VerifyKey) + '</code>' : '') + '</p>'
            + sec('section-limits', usage) + sec('section-transport', transport) + sec('section-tls', tls)
            + sec('section-routing', routing) + sec('section-access', access);
    }

    // detailBlock is the open details with the link to the other view, when
    // that view shows more or less.
    function detailBlock(r) {
        var full = !!fullDetail[r.Id], shown = detail(r, full);
        var link = shown !== detail(r, !full)
            ? '<button type="button" class="hl-link hl-detail-toggle" data-id="' + r.Id + '"><span langtag="' + (full ? 'word-detailsless' : 'word-detailsall') + '"></span></button>' : '';
        return detailGrid(shown) + link;
    }
    // ownRow is the row of an entry in its own host, not an inherited copy.
    function ownRow(id) { return $cards.find('.hl-row[data-id="' + id + '"]').not('.hl-inh-row'); }
    // drawDetail redraws the details of one row, nothing else.
    function drawDetail(id) {
        var li = ownRow(id), r = byId[id];
        if (!li.length || !r) return;
        li.find('.hl-detail-wrap').html(openDetail[id] ? detailBlock(r) : '');
        lang('#hlCards .hl-row[data-id="' + id + '"]');
    }
    function toggleDetail(id) {
        if (openDetail[id]) delete openDetail[id]; else openDetail[id] = true;
        drawDetail(id);
        if (openDetail[id] && live) live.now();
    }

    /* ---------- live status ---------- */

    var LIVE_FIELDS = ['UploadRate', 'DownloadRate', 'NowConn', 'Client.IsConnect', 'IsClose', 'Flow.InletFlow', 'Flow.ExportFlow', 'ActualFlow', 'FlowRemain'];

    // setLive puts text into the values marked key of li, when it differs
    function setLive(li, key, text) {
        li.find('[data-hl="' + key + '"]').each(function () {
            var el = this.querySelector('.v') || this;
            if (el.textContent !== text) el.textContent = text;
        });
    }
    // patchRow brings the drawn row of r up to date without drawing it again
    function patchRow(r, changed) {
        var li = ownRow(r.Id);
        if (!li.length) return;
        var online = !!(r.Client && r.Client.IsConnect), f = r.Flow || {};
        li.toggleClass('hl-offline', !online);
        li.find('.hl-dot').toggleClass('hl-dot-on', online);
        if (changed.IsClose) {
            li.toggleClass('hl-off', !!r.IsClose);
            li.find('.nps-switch').replaceWith(npsList.switchHtml(!r.IsClose, {'data-toggle': r.Id}));
            lang('#hlCards .hl-row[data-id="' + r.Id + '"] .hl-ctrl');
        }
        setLive(li, 'speed', changeunit(speedOf(r)) + '/s');
        setLive(li, 'conn', String(r.NowConn || 0));
        li.find('.hl-stats').toggleClass('hl-idle', isIdle(r));
        if (openDetail[r.Id]) {
            setLive(li, 'inlet', changeunit(f.InletFlow));
            setLive(li, 'export', changeunit(f.ExportFlow));
            setLive(li, 'actual', changeunit(r.ActualFlow != null ? r.ActualFlow : actualFlow(f)));
            setLive(li, 'remain', changeunit(r.FlowRemain != null ? r.FlowRemain : flowRemain(f)));
        }
    }
    // liveTask asks for the values of the drawn entries; not while a move or
    // a menu is open.
    function liveTask(eligible) {
        if (busy || $cards.hasClass('hl-busy') || $('.nps-menu').length) return null;
        var items = [];
        $cards.find('.hl-row[data-id]').not('.hl-inh-row').each(function () {
            items.push({id: Number(this.getAttribute('data-id')), fields: LIVE_FIELDS});
        });
        if (!items.length) return null;
        var serial = loadSerial;
        return $.ajax({type: 'POST', url: cfg.base + '/live/status', dataType: 'json', timeout: 10000,
            data: {resource: 'host', items: JSON.stringify(items.slice(0, 500))}
        }).done(function (res) {
            if (!eligible() || serial !== loadSerial || !res || !Array.isArray(res.rows)) return;
            res.rows.forEach(function (patch) {
                var r = byId[patch.Id], changed = {};
                if (!r) return;
                Object.keys(patch).forEach(function (k) {
                    if (k === 'Id') return;
                    if (JSON.stringify(npsLivePath(r, k)) !== JSON.stringify(patch[k])) changed[k] = true;
                    npsLiveAssign(r, k, patch[k]);
                });
                if (Object.keys(changed).length) patchRow(r, changed);
            });
        });
    }

    /* ---------- inherited entries ---------- */

    function pump() {
        while (fetchActive < FETCH_PARALLEL && fetchQueue.length) {
            fetchActive++;
            fetchQueue.shift()(function () { fetchActive--; pump(); });
        }
    }
    function match(data) {
        if (cfg.clientScoped) data.client_id = cfg.clientId;
        return $.post(cfg.base + '/index/hostmatch', data, null, 'json');
    }
    // inherited are the entries of a host's effective table that a wildcard
    // ancestor holds.
    function inherited(host) {
        var key = normHost(host);
        if (inheritCache[key]) return inheritCache[key];
        var d = $.Deferred();
        inheritCache[key] = d.promise();
        fetchQueue.push(function (done) {
            match({host: host, scheme: 'https', path: ''}).done(function (res) {
                var list = [];
                if (res && res.code === 1 && res.data) {
                    (res.data.table || []).forEach(function (e, i) { if (e.inherited) { e.place = i + 1; list.push(e); } });
                    (res.data.excluded || []).forEach(function (e) { e.excluded = true; list.push(e); });
                }
                d.resolve(list);
            }).fail(function () { d.resolve([]); }).always(done);
        });
        pump();
        return inheritCache[key];
    }

    // inhRow is an entry a host takes from a wildcard: with the actions to
    // override it here or stop taking it, or, if this host is left out of
    // it, to take it again.
    function inhRow(e, host) {
        var name = (groups.filter(function (g) { return g.host === host; })[0] || {}).name || host;
        var body = e.location_kind === 'other' || !e.id
            ? '<span class="hl-muted" langtag="word-loc-other"></span>'
            : kindChip(e.location_kind, e.location) + '<code class="hl-path">' + esc(pathOf(e.location)) + '</code>'
                + (e.target ? '<span class="hl-arrow" aria-hidden="true">→</span><code class="hl-target">' + esc(e.target) + '</code>' : '');
        var acts = '';
        if (e.id) {
            acts += '<button type="button" class="nps-btn nps-btn-small hl-goto" data-id="' + e.id + '" data-host="' + esc(e.pattern) + '"><span class="sr-only" langtag="word-source"></span>#' + e.id + '</button>';
            if (e.excluded) {
                acts += '<button type="button" class="nps-btn nps-btn-small hl-include" data-id="' + e.id + '" data-host="' + esc(e.excluded_by) + '"><i class="fa fa-undo" aria-hidden="true"></i><span langtag="word-reinherit"></span></button>';
            } else {
                acts += '<a class="nps-btn nps-btn-small" href="' + esc(cfg.addURL + '&host=' + encodeURIComponent(name) + '&location=' + encodeURIComponent(e.location)) + '"><i class="fa fa-pen" aria-hidden="true"></i><span langtag="word-overridehere"></span></a>'
                    + '<button type="button" class="nps-btn nps-btn-small hl-exclude" data-id="' + e.id + '" data-host="' + esc(host) + '"><i class="fa fa-ban" aria-hidden="true"></i><span langtag="word-noinherit"></span></button>';
            }
        }
        return '<li class="hl-row hl-inh-row' + (e.excluded ? ' hl-excluded' : '') + '" data-id="' + (e.id || 0) + '" tabindex="-1"><span class="hl-lead"><span class="hl-rank" aria-hidden="true">' + (e.excluded ? '–' : e.place) + '</span></span>'
            + '<div class="hl-main"><div class="hl-route">' + body + '</div>'
            + (e.excluded ? '<p class="hl-muted"><span langtag="info-notinherited"></span>' + (e.excluded_by && e.excluded_by !== host ? ' <code>' + esc(e.excluded_by) + '</code>' : '') + '</p>' : '')
            + warnLines(e.route_warnings) + '</div>'
            + (acts ? '<div class="hl-ctrl hl-inh-acts">' + acts + '</div>' : '')
            + '</li>';
    }

    function drawInherited(host, list) {
        var box = $cards.find('.hl-inherited').filter(function () { return this.getAttribute('data-host') === host; });
        var chips = $cards.find('.hl-inh-chips').filter(function () { return this.getAttribute('data-host') === host; });
        if (!box.length || !list.length) return;
        var patterns = [];
        list.forEach(function (e) { if (patterns.indexOf(e.pattern) < 0) patterns.push(e.pattern); });
        var safe = host.replace(/[^a-z0-9]/g, '_');
        chips.html(patterns.map(function (p, i) {
            var on = list.filter(function (e) { return e.pattern === p && !e.excluded; }).length;
            var off = list.filter(function (e) { return e.pattern === p && e.excluded; }).length;
            return '<button type="button" class="hl-chip hl-chip-btn hl-chip-inh" data-target="hl-inh-' + safe + '-' + i + '" aria-controls="hl-inh-' + safe + '-' + i + '">'
                + '<i class="fa fa-level-up-alt fa-rotate-90" aria-hidden="true"></i>'
                + tpl('info-inheritchip', {host: p, n: on}) + (off ? tpl('info-inheritchipoff', {n: off}) : '') + '</button>';
        }).join(''));
        box.html(patterns.map(function (p, i) {
            var items = list.filter(function (e) { return e.pattern === p; });
            var on = items.filter(function (e) { return !e.excluded; }).length;
            return '<details class="hl-inh" id="hl-inh-' + safe + '-' + i + '"><summary><i class="fa fa-level-up-alt fa-rotate-90" aria-hidden="true"></i>'
                + '<span langtag="word-inheritfrom"></span> <code>' + esc(p) + '</code><span class="hl-muted">· ' + tpl('info-routecount', {n: on}) + '</span></summary><ol class="hl-rows">'
                + items.map(function (e) { return inhRow(e, host); }).join('') + '</ol></details>';
        }).join(''));
        lang('.hl-card[data-host="' + host.replace(/"/g, '') + '"]');
        fillTpl();
    }

    // excluding: host stops (exclude) or starts again taking entry id
    function setExcluded(id, host, exclude, btn) {
        if (busy) return;
        busy = true;
        if (btn) btn.disabled = true;
        $.post(cfg.base + '/index/hostexclude', {id: id, host: host, exclude: exclude ? 1 : 0}, null, 'json').done(function (res) {
            if (!res || !res.status) showMsg(langreply(res && res.msg), 'error', 5000);
        }).always(function () { busy = false; load(true); });
    }
    $(document).on('click', '#hlCards .hl-exclude', function () { setExcluded(Number(this.getAttribute('data-id')), this.getAttribute('data-host'), true, this); });
    $(document).on('click', '#hlCards .hl-include', function () { setExcluded(Number(this.getAttribute('data-id')), this.getAttribute('data-host'), false, this); });
    $(document).on('click', '#hlCards .hl-chip-inh', function () {
        var d = document.getElementById(this.getAttribute('data-target'));
        if (!d) return;
        d.open = true;
        d.scrollIntoView({block: 'nearest', behavior: calm() ? 'auto' : 'smooth'});
        d.querySelector('summary').focus({preventScroll: true});
    });
    $(document).on('click', '#hlCards .hl-reach-toggle', function () {
        var h = this.getAttribute('data-host');
        if (openReach[h]) delete openReach[h]; else openReach[h] = true;
        render();
        $cards.find('.hl-reach-toggle').filter(function () { return this.getAttribute('data-host') === h; }).focus();
    });

    /* ---------- going to an entry ---------- */

    // goto shows the entry id and lights it: under the card of host when it
    // is drawn there (own or inherited), else in its own card. A search or
    // page that hides it is changed.
    function goto(id, host) {
        var want = normHost(host);
        function find() {
            var rows = $cards.find('.hl-row[data-id="' + id + '"]').get();
            return rows.filter(function (r) { return $(r).closest('.hl-card').attr('data-host') === want; })[0] || rows[0];
        }
        var el = find();
        if (!el && byId[id]) {
            var h = normHost(byId[id].Host);
            if (!visibleGroups().some(function (v) { return v.group.host === h && v.rows.indexOf(byId[id]) >= 0; })) {
                query = '';
                $('#hlSearch').val('');
            }
            var vis = visibleGroups();
            for (var i = 0; i < vis.length; i++) if (vis[i].group.host === h) { page = pg.pageOf(i); break; }
            render();
            el = find();
        }
        if (!el) { showMsg(t('info-routehidden'), 'warning', 4000); return; }
        var details = $(el).closest('details').get(0);
        if (details) details.open = true;
        el.scrollIntoView({block: 'center', behavior: calm() ? 'auto' : 'smooth'});
        el.focus({preventScroll: true});
        el.classList.remove('hl-flash');
        void el.offsetWidth;
        el.classList.add('hl-flash');
        setTimeout(function () { el.classList.remove('hl-flash'); }, 2600);
    }

    /* ---------- moving regular expressions ---------- */

    // moveSteps moves the regular expression id by steps places (negative:
    // earlier), one server move per request, then reloads once.
    function moveSteps(id, steps, part) {
        if (busy || !steps) return;
        busy = true;
        $cards.addClass('hl-busy');
        var dir = steps < 0 ? 'up' : 'down', left = Math.abs(steps);
        focusAfter = {id: id, part: part || 'more'};
        function finish() {
            busy = false;
            $cards.removeClass('hl-busy');
            load(true);
        }
        (function next() {
            if (left-- <= 0) { finish(); return; }
            $.post(cfg.base + '/index/hostmove', {id: id, dir: dir}, function (res) {
                if (res && res.status) { next(); return; }
                showMsg(langreply(res && res.msg), 'error', 5000);
                finish();
            }, 'json').fail(function () { finish(); });
        })();
    }

    // Dragging by the handle uses pointer events (mouse, touch, pen); the
    // arrow keys on the handle and the menu do the same without a pointer.
    (function () {
        var drag = null;
        function clear() { $cards.find('.hl-row').removeClass('hl-drop-before hl-drop-after'); }
        function target(y) {
            var others = drag.peers.filter(function (p) { return p !== drag.li; }), n = 0;
            others.forEach(function (p) { var r = p.getBoundingClientRect(); if (y > r.top + r.height / 2) n++; });
            clear();
            if (n < others.length) $(others[n]).addClass('hl-drop-before'); else $(others[n - 1]).addClass('hl-drop-after');
            return n;
        }
        function end(apply) {
            if (!drag) return;
            var d = drag;
            drag = null;
            d.grip.removeEventListener('pointermove', onMove);
            d.grip.removeEventListener('pointerup', onUp);
            d.grip.removeEventListener('pointercancel', onCancel);
            document.removeEventListener('keydown', onKey, true);
            try { d.grip.releasePointerCapture(d.pointer); } catch (e) { /* already released */ }
            clear();
            d.li.classList.remove('hl-dragging');
            document.body.classList.remove('hl-dragging-body');
            if (apply && d.to !== d.from) moveSteps(Number(d.li.getAttribute('data-id')), d.to - d.from, 'grip');
        }
        function onMove(e) { if (drag) drag.to = target(e.clientY); }
        function onUp() { end(true); }
        function onCancel() { end(false); }
        function onKey(e) {
            if (e.key !== 'Escape') return;
            e.preventDefault();
            e.stopPropagation();
            end(false);
        }
        $(document).on('pointerdown', '#hlCards .hl-grip', function (e) {
            var ev = e.originalEvent;
            if (busy || (ev.pointerType === 'mouse' && ev.button !== 0)) return;
            var li = this.closest('.hl-row');
            var peers = $(li).closest('.hl-rows').children('.hl-row').filter(function () { return $(this).find('.hl-grip').length; }).get();
            if (peers.length < 2) return;
            e.preventDefault();
            drag = {grip: this, li: li, peers: peers, from: peers.indexOf(li), pointer: ev.pointerId};
            drag.to = drag.from;
            this.setPointerCapture(ev.pointerId);
            li.classList.add('hl-dragging');
            document.body.classList.add('hl-dragging-body');
            this.addEventListener('pointermove', onMove);
            this.addEventListener('pointerup', onUp);
            this.addEventListener('pointercancel', onCancel);
            document.addEventListener('keydown', onKey, true);
        });
        $(document).on('keydown', '#hlCards .hl-grip', function (e) {
            var up = e.key === 'ArrowUp', down = e.key === 'ArrowDown';
            if (!up && !down) return;
            e.preventDefault();
            var li = this.closest('.hl-row'), can = $(li).children('[data-up]');
            if (can.attr(up ? 'data-up' : 'data-down') !== '1') return;
            moveSteps(Number(li.getAttribute('data-id')), up ? -1 : 1, 'grip');
        });
    })();

    /* ---------- the ⋯ menu ---------- */

    function openMenu(button) {
        var id = Number(button.getAttribute('data-menu')), r = byId[id];
        if (!r) return;
        var can = $(button.closest('.hl-row')).children('[data-up]');
        npsList.menu.open(button, [
            {icon: 'fa-info-circle', label: 'word-details', act: 'detail'},
            r.Host.charAt(0) !== '*' && {icon: 'fa-external-link-alt', label: 'word-opensite', href: hostURL(r), blank: true},
            '-',
            can.attr('data-up') === '1' && {icon: 'fa-arrow-up', label: 'word-movup', act: 'up'},
            can.attr('data-down') === '1' && {icon: 'fa-arrow-down', label: 'word-movdown', act: 'down'},
            '-',
            {icon: r.IsClose ? 'fa-play' : 'fa-pause', label: r.IsClose ? 'word-start' : 'word-stop', act: 'toggle'},
            {icon: 'fa-eraser', label: 'word-clearflow', act: 'clear'},
            {icon: 'fa-trash', label: 'word-delete', act: 'delete', danger: true}
        ], function (act) { menuAct(act, id); });
    }
    function menuAct(act, id) {
        var r = byId[id];
        if (!r) return;
        switch (act) {
            case 'detail':
                toggleDetail(id);
                break;
            case 'up': case 'down':
                moveSteps(id, act === 'up' ? -1 : 1, 'more');
                break;
            case 'toggle':
                submitform(r.IsClose ? 'start' : 'stop', cfg.base + (r.IsClose ? '/index/starthost' : '/index/stophost'), {id: id});
                break;
            case 'clear':
                submitform('clear', cfg.base + '/index/clearhost', {id: id, mode: 'flow'}, null, r.Host + (r.Location || ''));
                break;
            case 'delete':
                submitform('delete', cfg.base + '/index/delhost', {id: id}, null, r.Host + (r.Location || ''));
                break;
        }
    }
    // a click on an entry, away from its controls and open details, shows or
    // hides the details, as the menu item does
    // while selecting it ticks or unticks the entry instead
    $(document).on('click', '#hlCards .hl-row', function (e) {
        if ($(this).is('.hl-inh-row, .hl-reach-row')) return;
        if (selecting) {
            var box = $(this).find('[data-select]');
            if ($(e.target).closest('button, a, input, label, select').length || !box.length) return;
            box.prop('checked', !box.prop('checked')).trigger('change');
            return;
        }
        if ($(e.target).closest('button, a, input, label, select, .nps-detail, .hl-warn').length) return;
        if (String(window.getSelection && window.getSelection())) return;
        toggleDetail(Number(this.getAttribute('data-id')));
    });
    // Enter or Space on the focused row does the same
    $(document).on('keydown', '#hlCards .hl-row', function (e) {
        if (e.target !== this || (e.key !== 'Enter' && e.key !== ' ') || $(this).is('.hl-inh-row, .hl-reach-row')) return;
        e.preventDefault();
        var box = $(this).find('[data-select]');
        if (selecting) { if (box.length) box.prop('checked', !box.prop('checked')).trigger('change'); return; }
        toggleDetail(Number(this.getAttribute('data-id')));
    });
    $(document).on('click', '#hlCards .hl-detail-toggle', function () {
        var id = Number(this.getAttribute('data-id'));
        fullDetail[id] = !fullDetail[id];
        drawDetail(id);
        ownRow(id).find('.hl-detail-toggle').focus();
    });
    $(document).on('click', '#hlCards .hl-more', function (e) {
        e.stopPropagation();
        openMenu(this);
    });

    /* ---------- status switch ---------- */

    $(document).on('click', '#hlCards .nps-switch', function () {
        var id = Number(this.getAttribute('data-toggle')), r = byId[id];
        if (!r || busy) return;
        submitform(r.IsClose ? 'start' : 'stop', cfg.base + (r.IsClose ? '/index/starthost' : '/index/stophost'), {id: id}, this);
    });

    /* ---------- selection and batch ---------- */

    function selectedRows() { return Object.keys(selected).map(function (id) { return byId[id]; }).filter(Boolean); }
    function updateBatch() {
        var n = selectedRows().length;
        $('#hlBatch').prop('hidden', !selecting);
        $('#hlBatchCount').html(tpl('info-selectedcount', {count: n}));
        $('#hlBatch [data-batch]').prop('disabled', busy || !n);
        $('#hlSelectToggle').attr('aria-pressed', String(selecting)).toggleClass('nps-btn-active', selecting)
            .find('span').attr('langtag', selecting ? 'word-selectdone' : 'word-selectmode');
        $('#hostPage').toggleClass('hl-selecting', selecting);
    }
    $('#hlSelectToggle').on('click', function () {
        selecting = !selecting;
        if (!selecting) selected = {};
        render();
    });
    $(document).on('change', '#hlCards [data-select]', function () {
        var id = this.getAttribute('data-select');
        if (this.checked) selected[id] = true; else delete selected[id];
        $(this).closest('.hl-row').toggleClass('hl-selected', this.checked);
        updateBatch();
        lang('#hlBatch');
        fillTpl();
    });
    $('#hlSelectVisible').on('click', function () {
        visibleGroups().forEach(function (v) { v.rows.forEach(function (r) { selected[r.Id] = true; }); });
        render();
    });
    $('#hlBatch [data-batch]').on('click', function () {
        if (busy) return;
        var action = this.getAttribute('data-batch'), rows = selectedRows();
        if (!rows.length) return;
        npsConfirm(listBatchQuestion('host', action, $(this).text().trim(), rows.length), function () { runBatch(action, rows); }, {danger: action === 'delete'});
    });
    function runBatch(action, rows) {
        busy = true;
        $('#hostPage').attr('aria-busy', 'true');
        updateBatch();
        runListBatch('host', cfg.base, action, rows, function (done, total) {
            $('#hlBatchCount').html(tpl('info-batchprogress', {done: done, total: total}));
            fillTpl();
        }, function (message, failed) {
            busy = false;
            $('#hostPage').removeAttr('aria-busy');
            selected = {};
            showBatchResult(message, failed);
            load(true);
        });
    }

    /* ---------- search, pages, refresh ---------- */

    var searchTimer = null;
    $('#hlSearch').on('input', function () {
        var v = this.value;
        clearTimeout(searchTimer);
        searchTimer = setTimeout(function () { query = v; page = 1; render(); }, 150);
    });
    $('#hlRefresh').on('click', function () { load(true); });
    // the filters sit in a popover: a count badge on its button, a clear link inside
    var $filterBtn = $('#hlFilterBtn'), $filterPop = $('#hlFilterPop');
    function drawFilterState() {
        var n = ['client', 'status', 'state'].filter(function (k) { return filters[k]; }).length;
        $('#hlFilterBadge').text(n).prop('hidden', !n);
        $('#hlFilterClear').prop('hidden', !n);
        $filterBtn.toggleClass('hl-active', !!n);
    }
    function setFilterPop(open, refocus) {
        $filterPop.prop('hidden', !open);
        $filterBtn.attr('aria-expanded', String(open));
        if (open) $filterPop.find('select:visible').first().focus();
        else if (refocus) $filterBtn.focus();
    }
    $filterBtn.on('click', function () { setFilterPop($filterPop.prop('hidden')); });
    $(document).on('mousedown touchstart', function (e) {
        if (!$filterPop.prop('hidden') && !$(e.target).closest('.hl-filter-wrap').length) setFilterPop(false);
    });
    $('.hl-filter-wrap').on('keydown', function (e) {
        if (e.key === 'Escape' && !$filterPop.prop('hidden')) { e.preventDefault(); e.stopPropagation(); setFilterPop(false, true); }
    });
    $('#hlFilters select').on('change', function () {
        filters[this.getAttribute('data-filter')] = this.value;
        page = 1;
        drawFilterState();
        render();
    });
    $('#hlFilterClear').on('click', function () {
        filters = {client: '', status: '', state: ''};
        $('#hlFilters select').val('');
        page = 1;
        drawFilterState();
        render();
        $filterBtn.focus();
    });

    /* ---------- hit tester ---------- */

    // the drawer lives on the body, above the page's own stacking contexts
    var tester = document.getElementById('hlTester'), lastFocus = null;
    document.body.appendChild(tester);
    function openTester(host) {
        var f = document.getElementById('hlTestForm');
        if (tester.hidden) lastFocus = document.activeElement;
        tester.hidden = false;
        document.body.classList.add('hl-tester-open');
        if (host != null) { f.host.value = host; f.path.focus(); } else { (f.host.value ? f.path : f.host).focus(); }
    }
    function closeTester() {
        tester.hidden = true;
        document.body.classList.remove('hl-tester-open');
        if (lastFocus && document.contains(lastFocus)) lastFocus.focus({preventScroll: true});
    }
    $('#hlTestOpen').on('click', function () { openTester(null); });
    $('#hlTestClose').on('click', closeTester);
    $(tester).on('keydown', function (e) { if (e.key === 'Escape' && !$('.nps-menu').length) { e.preventDefault(); closeTester(); } });
    $(document).on('click', '#hlCards .hl-test-host', function () { openTester(this.getAttribute('data-host')); });
    $(document).on('click', '#hlCards .hl-goto', function () { goto(Number(this.getAttribute('data-id')), $(this).closest('.hl-card').attr('data-host')); });

    function entryButton(e, host, reason) {
        var target = e.id && byId[e.id] ? '<code class="hl-target">' + esc(byId[e.id].Target.TargetStr) + '</code>' : '';
        var body = e.location_kind === 'other' || !e.id ? '<span class="hl-muted" langtag="word-loc-other"></span>'
            : kindChip(e.location_kind, e.location) + '<code class="hl-path">' + esc(pathOf(e.location)) + '</code>';
        var inner = '<span class="hl-cand-route">' + body + '</span>'
            + '<span class="hl-cand-meta"><span>' + esc(e.pattern) + '</span>' + (e.id ? '<span>#' + e.id + '</span>' : '')
            + (e.inherited ? '<span langtag="word-inherited"></span>' : '') + (target ? '<span>→ ' + target + '</span>' : '') + '</span>'
            + (reason ? '<span class="hl-cand-reason" langtag="word-' + 'outcome-' + esc(reason) + '"></span>' : '');
        return e.id ? '<li><button type="button" class="hl-cand" data-id="' + e.id + '" data-host="' + esc(host) + '">' + inner + '</button></li>'
            : '<li><div class="hl-cand">' + inner + '</div></li>';
    }
    function entryList(list, host, withReason) {
        if (!list || !list.length) return '';
        return '<ol class="hl-cands">' + list.map(function (e) { return entryButton(e, host, withReason ? e.outcome : ''); }).join('') + '</ol>';
    }

    $('#hlTestForm').on('submit', function (ev) {
        ev.preventDefault();
        var f = this, data = {host: f.host.value.trim(), scheme: f.scheme.value, path: f.path.value.trim()};
        var out = $('#hitTestResult');
        if (!data.host) return;
        out.attr('aria-busy', 'true');
        match($.extend({}, data)).done(function (res) {
            if (!res || res.code !== 1) { out.html('<div class="hl-winner hl-none" langtag="word-nowinner"></div>'); lang('#hitTestResult'); return; }
            var d = res.data, host = data.host, html = '';
            html += '<p class="hl-chain"><span class="hl-muted" langtag="word-chain"></span> ' + (d.chain || []).map(function (l) {
                return '<code>' + esc(l.pattern) + '</code>' + (l.skipped ? ' <span class="hl-muted">(<span langtag="word-' + 'skipped-' + esc(l.skipped) + '"></span>)</span>' : '');
            }).join(' <span aria-hidden="true">→</span> ') + '</p>';
            if (data.path) {
                if (d.winner) {
                    var w = d.winner, wr = w.id && byId[w.id];
                    html += '<button type="button" class="hl-winner" data-id="' + (w.id || 0) + '" data-host="' + esc(host) + '"' + (w.id ? '' : ' disabled') + '>'
                        + '<span class="hl-winner-label" langtag="word-winner"></span>'
                        + '<span class="hl-route">' + kindChip(w.location_kind, w.location) + '<code class="hl-path">' + esc(pathOf(w.location)) + '</code>'
                        + (wr ? '<span class="hl-arrow" aria-hidden="true">→</span><code class="hl-target">' + esc(wr.Target.TargetStr) + '</code>' : '') + '</span>'
                        + '<span class="hl-cand-meta"><span>' + esc(w.pattern) + '</span>' + (w.id ? '<span>#' + w.id + '</span>' : '') + (w.inherited ? '<span langtag="word-inherited"></span>' : '') + '</span>'
                        + (d.rewritten ? '<span class="hl-winner-extra"><span class="hl-muted" langtag="word-rewritten"></span> <code>' + esc(d.rewritten) + '</code></span>' : '')
                        + (d.captures && d.captures.length ? '<span class="hl-winner-extra"><span class="hl-muted" langtag="word-captures"></span> ' + d.captures.map(function (c, i) { return '<code>$' + (i + 1) + '=' + esc(c) + '</code>'; }).join(' ') + '</span>' : '')
                        + '</button>';
                } else {
                    html += '<div class="hl-winner hl-none" langtag="word-nowinner"></div>';
                }
                var others = (d.candidates || []).filter(function (e) { return e.outcome !== 'won'; });
                if (others.length) html += '<h4 class="hl-sub" langtag="word-candidates"></h4>' + entryList(others, host, true);
            } else {
                html += '<h4 class="hl-sub" langtag="word-routeorder"></h4>' + entryList(d.table, host, false);
            }
            if (d.overridden && d.overridden.length) html += '<h4 class="hl-sub" langtag="word-overridden"></h4>' + entryList(d.overridden, host, false);
            out.html(html);
            lang('#hitTestResult');
        }).fail(function () {
            out.html('<div class="hl-winner hl-none" langtag="word-loadfail"></div>');
            lang('#hitTestResult');
        }).always(function () { out.removeAttr('aria-busy'); });
    });
    $(document).on('click', '#hitTestResult [data-id]', function () {
        var id = Number(this.getAttribute('data-id'));
        if (!id) return;
        if (window.matchMedia('(max-width: 767px)').matches) closeTester();
        goto(id, this.getAttribute('data-host'));
    });

    /* ---------- start ---------- */

    if (cfg.clientScoped) {
        $('#clientScope').text(' · ').append($('<span langtag="word-clientid"></span>'), document.createTextNode(' ' + new URLSearchParams(location.search).get('client_id')));
    }
    load(false);
    live = npsAutoRefresh(liveTask, '#hlLive', {compact: true});
})(window, jQuery);
