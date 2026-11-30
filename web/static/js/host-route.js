/* The URL route of a domain entry in the add and edit forms, and a live
 * preview of the entry among the stored ones.
 *
 * The server stores one string, `location`: a path ("/api/", the longest
 * prefix wins), "= /p" (exact), "^~ /p" (prefix that skips the regular
 * expressions), "~ re" and "~* re" (regular expression, the second ignoring
 * case). The simple mode asks what to forward and writes that string; the
 * advanced mode edits it as it is. Both write the hidden input named
 * location, so the request carries the one form it always had. Every stored
 * string has a simple form, so either mode opens any entry; the mode last
 * used is kept per browser.
 *
 * The preview posts the form to /index/hostpreview, which runs the proxy's
 * route selection with the draft in place of the stored entry: this script
 * only draws the answer (the place in the site, the entry that serves each
 * sample path, provable conflicts, the domains a subtree entry reaches) and
 * never decides a match itself.
 */
(function (window, $) {
    'use strict';

    var MODE_KEY = 'nps.hostRoute.mode';
    // longer modifiers first: "~*" before "~"
    var MODIFIER = /^(\^~|~\*|~|=)\s*([\s\S]*)$/;
    var PREVIEW_DELAY = 300;

    function t(key) {
        var c = window.languages && languages.content && languages.content[key.toLowerCase()];
        if (c && typeof c === 'object') c = c[languages.current] || c[languages['default']];
        return typeof c === 'string' ? c : key;
    }
    function esc(s) { return window.escapeHtml ? escapeHtml(s == null ? '' : String(s)) : String(s == null ? '' : s); }
    // tpl fills {name} in a translated string with escaped values; values
    // in raw are inserted as they are (markup built here).
    function tpl(key, args, raw) {
        var text = esc(t(key));
        Object.keys(args || {}).forEach(function (k) {
            text = text.split('{' + k + '}').join(raw && raw[k] ? args[k] : esc(args[k]));
        });
        return text;
    }
    function store(get, value) {
        try {
            if (get) return window.localStorage.getItem(MODE_KEY);
            window.localStorage.setItem(MODE_KEY, value);
        } catch (e) { /* private window or blocked storage */ }
        return null;
    }

    // parse splits a stored location into the simple form's answer.
    function parse(location) {
        location = String(location == null ? '' : location).trim();
        var m = MODIFIER.exec(location), mod = m ? m[1] : '', arg = m ? m[2].trim() : location;
        switch (mod) {
            case '=': return {kind: 'page', page: arg};
            case '^~': return {kind: 'dir', dir: arg, noregex: true};
            case '~': return {kind: 'regex', regex: arg};
            case '~*': return {kind: 'regex', regex: arg, fold: true};
        }
        if (arg === '' || arg === '/') return {kind: 'site'};
        return {kind: 'dir', dir: arg};
    }
    function slashed(p) {
        p = String(p == null ? '' : p).trim();
        return p && p.charAt(0) !== '/' ? '/' + p : p;
    }
    // compose is the stored location of an answer; a directory ends in /.
    function compose(a) {
        switch (a.kind) {
            case 'dir':
                var d = slashed(a.dir);
                if (!d) return '';
                if (d.slice(-1) !== '/') d += '/';
                return (a.noregex ? '^~ ' : '') + d;
            case 'page':
                var p = slashed(a.page);
                return p ? '= ' + p : '';
            case 'regex':
                var r = String(a.regex || '').trim();
                return r ? (a.fold ? '~* ' : '~ ') + r : '';
        }
        return '/';
    }
    // missing is the langtag of what the answer lacks, '' if complete.
    function missing(a) {
        if (a.kind === 'dir' && !slashed(a.dir)) return 'info-routeneeddir';
        if (a.kind === 'page' && !slashed(a.page)) return 'info-routeneedpage';
        if (a.kind === 'regex' && !String(a.regex || '').trim()) return 'info-routeneedregex';
        return '';
    }

    // entryText names an entry of a preview: #id, its route, its target and
    // the wildcard it comes from.
    function entryText(e, own) {
        if (!e) return '';
        if (e.location_kind === 'other' || !e.id) return '<span class="hr-entry">' + esc(t('word-loc-other')) + '</span>';
        return '<span class="hr-entry"><b>#' + e.id + '</b> <code>' + esc(e.location) + '</code>'
            + (e.target ? ' → <code>' + esc(e.target) + '</code>' : '')
            + (e.pattern && e.pattern !== own ? ' <span class="hr-from">' + tpl('info-routefrom', {host: e.pattern}) + '</span>' : '') + '</span>';
    }

    // bind connects the route controls, the subtree settings and the preview
    // of form. opts.base is the web base URL.
    function bind(form, opts) {
        opts = opts || {};
        var base = opts.base || '';
        var hidden = form.elements.location;
        var $f = $(form);
        var q = function (id) { return form.querySelector('#' + id); };
        var simple = q('hr_simple'), advanced = q('hr_advanced'), raw = q('hr_raw'), warn = q('location_warn');
        var dir = q('hr_dir'), page = q('hr_page'), regex = q('hr_regex'), noregex = q('hr_noregex'), fold = q('hr_fold');
        var exclude = form.elements.subtree_exclude;
        var preview = q('hr_preview'), notes = q('hr_notes'), list = q('hr_samples'), place = q('hr_place');
        var original = hidden.value;  // kept as stored until the route is edited
        var touched = false;
        var mode = store(true) === 'advanced' ? 'advanced' : 'simple';
        var samples = null;            // the paths the user chose, null for the server's
        var timer = null, token = 0, last = null, saved = false;

        function kind() {
            var c = form.querySelector('input[name="hr_kind"]:checked');
            return c ? c.value : 'site';
        }
        function answer() {
            return {kind: kind(), dir: dir.value, page: page.value, regex: regex.value, noregex: noregex.checked, fold: fold.checked};
        }
        function fill(loc) {
            var a = parse(loc);
            form.querySelector('input[name="hr_kind"][value="' + a.kind + '"]').checked = true;
            dir.value = a.dir || '';
            page.value = a.page || '';
            regex.value = a.regex || '';
            noregex.checked = !!a.noregex;
            fold.checked = !!a.fold;
        }
        function showSubs() {
            var k = kind();
            $(simple).find('.hr-sub').each(function () { this.hidden = this.getAttribute('data-kind') !== k; });
            $(simple).find('.hr-choice').each(function () {
                this.classList.toggle('hr-on', this.querySelector('input').checked);
            });
        }
        function setMode(m, focus) {
            if (m === mode && simple.hidden === (m === 'advanced')) return;
            if (m === 'advanced') raw.value = hidden.value;
            else fill(hidden.value);
            mode = m;
            simple.hidden = m !== 'simple';
            advanced.hidden = m !== 'advanced';
            $f.find('.hr-mode').each(function () { this.setAttribute('aria-checked', String(this.getAttribute('data-mode') === m)); });
            store(false, m);
            showSubs();
            sync(false);
            if (focus) (m === 'advanced' ? raw : form.querySelector('input[name="hr_kind"]:checked')).focus();
        }

        function wild() { return (form.elements.host.value || '').trim().charAt(0) === '*'; }
        function subtreeOn() { return wild() && form.elements.subtree.value === '1'; }

        // sync writes the hidden location and shows the settings that apply.
        function sync(edited) {
            if (edited) touched = true;
            var need = '';
            if (mode === 'simple') {
                showSubs();
                var a = answer();
                need = missing(a);
                if (touched) hidden.value = compose(a);
            } else if (touched) {
                hidden.value = raw.value.trim();
            }
            if (!touched) hidden.value = original;
            var m = MODIFIER.exec(hidden.value.trim()), isRegex = !!m && (m[1] === '~' || m[1] === '~*');
            var path = m ? m[2].trim() : hidden.value.trim();
            if (!need && mode === 'advanced' && !isRegex && path && path.charAt(0) !== '/') need = 'info-locwarn';
            localError(need ? t(need) : '');
            document.getElementById('priority').style.display = isRegex ? '' : 'none';
            if (!isRegex) form.elements.priority.value = '0';
            document.getElementById('subtree').style.display = wild() ? '' : 'none';
            if (!wild() && form.elements.subtree.value !== '0') {
                form.elements.subtree.value = '0';
                $(form.elements.subtree).trigger('nps:sync');
            }
            // a disabled field is not sent: turning subtree off clears it
            document.getElementById('subtree_exclude_group').style.display = subtreeOn() ? '' : 'none';
            exclude.disabled = !subtreeOn();
            showRewrite();
            schedule();
        }
        var localMsg = '', serverMsg = '';
        function localError(msg) { localMsg = msg; showError(); }
        function showError() {
            var msg = localMsg || serverMsg;
            warn.hidden = !msg;
            warn.textContent = msg;
        }

        /* ---------- the path sent to the backend (path_rewrite) ---------- */

        // The stored path_rewrite is one template (see the reference
        // docs): ${path}, ${suffix} (prefix and exact), $1, ${name} (regex),
        // $$. The choices write it; parseRewrite reads a template back into
        // the choice that writes it, custom when none does. The server
        // checks the template and computes the results (hostpreview).
        var rwHidden = form.elements.path_rewrite, rwPrefix = q('hr_rw_prefix'), rwFixed = q('hr_rw_fixed'), rwTmpl = q('hr_rw_tmpl');
        var rwVars = q('hr_rw_vars'), rwWarn = q('hr_rw_warn'), rwResults = q('hr_rw_results'), rwFrom = q('hr_rw_from');
        function lit(v) { return String(v).split('$').join('$$'); }
        function unlit(v) { return String(v).split('$$').join('$'); }
        function plain(v) { return !/\$(?!\$)/.test(String(v).split('$$').join('')); }
        // locKind is the kind of the route being edited: prefix, exact or regex
        function locKind() {
            var a = parse(hidden.value);
            return a.kind === 'regex' ? 'regex' : a.kind === 'page' ? 'exact' : 'prefix';
        }
        // the choices each kind offers; a prefix of / has nothing to strip
        function offered(k) {
            if (k === 'regex' || k === 'exact') return {keep: 1, fixed: 1, custom: 1};
            var root = parse(hidden.value).kind === 'site';
            return root ? {keep: 1, swap: 1, fixed: 1, custom: 1} : {keep: 1, strip: 1, swap: 1, fixed: 1, custom: 1};
        }
        function parseRewrite(v, k) {
            if (!v) return {rw: 'keep'};
            if (k === 'prefix' && v === '${suffix}') return {rw: 'strip'};
            var m = /^(\/[\s\S]*)\$\{suffix\}$/.exec(v);
            if (k === 'prefix' && m && plain(m[1])) return {rw: 'swap', prefix: unlit(m[1])};
            if (v.charAt(0) === '/' && plain(v)) return {rw: 'fixed', fixed: unlit(v)};
            return {rw: 'custom'};
        }
        function rwChoice() {
            var c = form.querySelector('input[name="hr_rw"]:checked');
            return c ? c.value : 'keep';
        }
        function composeRewrite() {
            switch (rwChoice()) {
                case 'strip': return '${suffix}';
                case 'swap': var p = slashed(rwPrefix.value).replace(/\/+$/, ''); return p ? lit(p) + '${suffix}' : '';
                case 'fixed': var f = slashed(rwFixed.value); return f ? lit(f) : '';
                case 'custom': return rwTmpl.value.trim();
            }
            return '';
        }
        function showRewrite() {
            var k = locKind(), offer = offered(k), choice = rwChoice();
            if (!offer[choice]) {
                // a choice the route kind lacks keeps its template as custom
                rwTmpl.value = rwHidden.value;
                form.querySelector('input[name="hr_rw"][value="custom"]').checked = true;
                choice = 'custom';
            }
            $(form).find('.hr-rw-choice').each(function () {
                this.hidden = !offer[this.getAttribute('data-rw')];
                this.classList.toggle('hr-on', this.querySelector('input').checked);
            });
            $(form).find('.hr-rw-sub').each(function () { this.hidden = this.getAttribute('data-rw') !== choice; });
            var a = parse(hidden.value), from = a.kind === 'dir' ? compose($.extend({}, a, {noregex: false})) : '/';
            rwFrom.innerHTML = tpl(a.kind === 'site' ? 'info-rw-add' : 'info-rw-swap', {from: '<code>' + esc(from) + '</code>'}, {from: true});
        }
        function fillRewrite(v) {
            var r = parseRewrite(v, locKind());
            form.querySelector('input[name="hr_rw"][value="' + r.rw + '"]').checked = true;
            rwPrefix.value = r.prefix || '';
            rwFixed.value = r.fixed || '';
            rwTmpl.value = v;
        }
        function syncRewrite() {
            rwHidden.value = composeRewrite();
            if (rwChoice() !== 'custom') rwTmpl.value = rwHidden.value;
            showRewrite();
            schedule();
        }
        // the variables of the route kind as chips, each with its value for
        // the first sample path the draft matches
        function drawVars(d) {
            var k = locKind(), first = null;
            (d && d.samples || []).some(function (s) { if (s.matches && (s.captures || k !== 'regex')) { first = s; return true; } return false; });
            var vars = [{v: '${path}', val: first && first.path}];
            if (k === 'prefix') vars.push({v: '${suffix}', val: first && suffixOf(first.path)});
            (k === 'regex' && d && d.groups || []).forEach(function (name, i) {
                var val = first && first.captures ? first.captures[i] : null;
                vars.push({v: '$' + (i + 1), val: val});
                if (name) vars.push({v: '${' + name + '}', val: val});
            });
            rwVars.innerHTML = vars.map(function (x) {
                return '<button type="button" class="hr-rw-var" data-var="' + esc(x.v) + '"><code>' + esc(x.v) + '</code>'
                    + (x.val != null ? '<span class="hr-muted">' + esc(x.val === '' ? '""' : x.val) + '</span>' : '') + '</button>';
            }).join('');
        }
        // suffixOf shows ${suffix} of a sample for the chip; the result
        // lines come from the server
        function suffixOf(p) {
            var a = parse(hidden.value), loc = a.kind === 'dir' ? compose($.extend({}, a, {noregex: false})) : a.kind === 'page' ? '' : '/';
            if (!loc || p.indexOf(loc) !== 0) return '';
            var rest = p.slice(loc.length);
            return rest && loc.slice(-1) === '/' ? '/' + rest : rest;
        }
        function drawRewrite(d) {
            drawVars(d);
            var rows = (d && d.samples || []).filter(function (s) { return s.matches; });
            if (!rwHidden.value) { rwResults.innerHTML = ''; return; }
            if (!rows.length) { rwResults.innerHTML = '<li class="hr-muted">' + esc(t('info-rw-nomatch')) + '</li>'; return; }
            rwResults.innerHTML = rows.map(function (s) {
                return '<li><code>' + esc(s.path) + '</code> <span aria-hidden="true">→</span> <code class="hr-rw-out">' + esc(s.own_rewritten || s.path) + '</code></li>';
            }).join('');
        }

        /* ---------- preview ---------- */

        function schedule() {
            clearTimeout(timer);
            timer = setTimeout(request, PREVIEW_DELAY);
        }
        function payload(id) {
            var data = $f.serializeArray().filter(function (p) { return p.name.indexOf('hr_') !== 0; });
            if (samples) data.push({name: 'samples', value: samples.join('\n')});
            if (id) {
                data = data.filter(function (p) { return p.name !== 'id'; });
                data.push({name: 'id', value: String(id)});
            }
            return data;
        }
        function request() {
            if (saved) return;
            if (!(form.elements.host.value || '').trim() || localMsg) {
                serverMsg = '';
                showError();
                if (!localMsg) preview.hidden = true;
                return;
            }
            var mine = ++token;
            preview.setAttribute('aria-busy', 'true');
            $.post(base + '/index/hostpreview', payload(), null, 'json').done(function (res) {
                if (mine !== token) return;
                if (!res || res.code !== 1 || !res.data) { preview.hidden = true; return; }
                draw(res.data);
            }).always(function () { if (mine === token) preview.removeAttribute('aria-busy'); });
        }

        function sampleRow(path) {
            var li = document.createElement('li');
            li.className = 'hr-sample';
            li.innerHTML = '<span class="hr-mark" aria-hidden="true"></span>'
                + '<input class="form-control nps-mono hr-sample-path" type="text" inputmode="url" autocomplete="off" autocapitalize="off" spellcheck="false">'
                + '<button type="button" class="hr-sample-del"><i class="fa fa-times" aria-hidden="true"></i><span class="sr-only"></span></button>'
                + '<span class="hr-result"></span>';
            var input = li.querySelector('input');
            input.value = path;
            input.setAttribute('aria-label', t('word-samplepath'));
            li.querySelector('.sr-only').textContent = t('word-delete');
            return li;
        }
        function readSamples() {
            samples = $(list).find('.hr-sample-path').map(function () { return this.value.trim(); }).get().filter(Boolean);
            schedule();
        }
        function resultText(s, own) {
            if (s.won) {
                return '<span class="hr-ok">' + esc(t('info-sampleours')) + '</span>'
                    + (s.rewritten ? '<span class="hr-rewrite">' + tpl('info-samplerewrite', {path: '<code>' + esc(s.rewritten) + '</code>'}, {path: true}) + '</span>' : '');
            }
            if (!s.winner) return '<span class="hr-no">' + esc(t(s.matches ? 'info-samplenone' : 'info-samplenomatch404')) + '</span>';
            return '<span class="hr-no">' + tpl(s.matches ? 'info-sampletaken' : 'info-samplenomatch', {entry: entryText(s.winner, own)}, {entry: true}) + '</span>';
        }
        function drawSamples(d) {
            var got = d.samples || [];
            var rows = $(list).children('.hr-sample').get();
            if (!samples || rows.length !== got.length) {
                // the server's samples, or a list that changed: draw it anew
                // unless a sample is being edited
                if (list.contains(document.activeElement)) return;
                list.innerHTML = '';
                got.forEach(function (s) { list.appendChild(sampleRow(s.path)); });
                rows = $(list).children('.hr-sample').get();
            }
            got.forEach(function (s, i) {
                var li = rows[i];
                li.classList.toggle('hr-won', !!s.won);
                li.querySelector('.hr-mark').innerHTML = s.won ? '<i class="fa fa-check"></i>' : '<i class="fa fa-times"></i>';
                li.querySelector('.hr-result').innerHTML = resultText(s, d.pattern);
            });
        }
        function warnText(w, d) {
            var who = entryText(w.entry, d.pattern), args = {entry: who, path: '<code>' + esc(w.witness) + '</code>'};
            var raw = {entry: true, path: true};
            if (!w.loses) return tpl('info-routeblocks', args, raw);
            return tpl({shadowed_by_regex: 'info-routeshadowed', equal_priority_overlap: 'info-routetie', blocked_by_noregex: 'info-routenoregexblock'}[w.reason] || 'info-routeshadowed', args, raw);
        }
        function hostList(hosts) {
            return hosts.map(function (h) { return '<code>' + esc(h) + '</code>'; }).join('、');
        }
        function draw(d) {
            last = d;
            // a path_rewrite error belongs to the path editor
            var rwErr = d.error && d.error.indexOf('path_rewrite') === 0;
            serverMsg = d.error && !rwErr ? tpl('info-routeinvalid', {msg: d.error}) : '';
            rwWarn.hidden = !rwErr;
            rwWarn.textContent = rwErr ? d.error : '';
            showError();
            if (d.error) { preview.hidden = true; rwResults.innerHTML = ''; return; }
            drawRewrite(d);
            preview.hidden = false;
            place.innerHTML = d.place ? tpl('info-routeplace', {n: d.place, total: d.total}) : '';
            var html = '';
            if (d.duplicate) html += '<p class="hr-note hr-bad"><i class="fa fa-ban" aria-hidden="true"></i> ' + esc(t('info-routedup')) + '</p>';
            (d.warnings || []).forEach(function (w) {
                html += '<p class="hr-note hr-warnline"><i class="fa fa-exclamation-triangle" aria-hidden="true"></i> ' + warnText(w, d)
                    + (w.moves ? ' <span class="hr-muted">' + esc(t('info-routemovelater')) + '</span>' : '') + '</p>';
            });
            if (subtreeOn()) {
                var n = (d.inherited_hosts || []).length;
                html += '<div class="hr-note hr-impact"><i class="fa fa-sitemap" aria-hidden="true"></i> <div>'
                    + (n ? tpl('info-routeimpact', {n: n, hosts: hostList(d.inherited_hosts)}, {hosts: true}) : esc(t('info-routeimpactnone')))
                    + ((d.overriding_hosts || []).length ? '<br><span class="hr-muted">' + tpl('info-routeimpactown', {hosts: hostList(d.overriding_hosts)}, {hosts: true}) + '</span>' : '')
                    + ((d.excluded_hosts || []).length ? '<br><span class="hr-muted">' + tpl('info-routeimpactexcluded', {hosts: hostList(d.excluded_hosts)}, {hosts: true}) + '</span>' : '')
                    + '</div></div>';
            }
            notes.innerHTML = html;
            drawSamples(d);
        }

        /* ---------- after saving with a conflict ---------- */

        // afterSave handles a saved entry whose route overlaps another: it
        // shows the conflicts with a button that moves a regular expression
        // before the entry that takes its paths, instead of leaving the page.
        function afterSave(res) {
            var id = Number(res.id) || Number(form.elements.id && form.elements.id.value) || 0;
            if (!id) return false;
            // the entry is saved: the draft preview would now meet itself
            saved = true;
            clearTimeout(timer);
            token++;
            var back = npsLeave;
            $.post(base + '/index/hostpreview', payload(id), null, 'json').done(function (r) {
                var d = r && r.code === 1 && r.data;
                var ws = d && (d.warnings || []).filter(function (w) { return w.loses; });
                if (!ws || !ws.length) { back(); return; }
                var moves = 0;
                ws.forEach(function (w) { moves = Math.max(moves, w.moves || 0); });
                var box = document.createElement('div');
                box.className = 'hr-saved';
                box.setAttribute('role', 'alert');
                box.innerHTML = '<p class="hr-saved-title"><i class="fa fa-check-circle" aria-hidden="true"></i> ' + esc(t('info-routesavedwarn')) + '</p>'
                    + ws.map(function (w) { return '<p class="hr-note hr-warnline">' + warnText(w, d) + '</p>'; }).join('')
                    + '<div class="hr-saved-actions">'
                    + (moves ? '<button type="button" class="btn btn-primary" data-act="move"><i class="fa fa-arrow-up" aria-hidden="true"></i> ' + esc(t('word-movefront')) + '</button>' : '')
                    + '<button type="button" class="btn btn-secondary" data-act="back">' + esc(t('word-backtolist')) + '</button></div>';
                preview.hidden = false;
                $(preview).find('.hr-preview-head, #hr_notes, #hr_samples, #hr_add_sample').attr('hidden', true);
                preview.querySelector('.col-sm-12').insertBefore(box, preview.querySelector('.col-sm-12').firstChild);
                box.scrollIntoView({block: 'center'});
                (box.querySelector('[data-act="move"]') || box.querySelector('[data-act="back"]')).focus();
                $(box).on('click', '[data-act="back"]', back);
                $(box).on('click', '[data-act="move"]', function () {
                    var left = moves, btn = this;
                    btn.disabled = true;
                    (function next() {
                        if (left-- <= 0) { back(); return; }
                        $.post(base + '/index/hostmove', {id: id, dir: 'up'}, function (m) {
                            if (m && m.status) { next(); return; }
                            btn.disabled = false;
                            showMsg(langreply(m && m.msg), 'error', 5000);
                        }, 'json').fail(function () { btn.disabled = false; });
                    })();
                });
            }).fail(back);
            return true;
        }
        window.npsSaveWarn = afterSave;
        // ok reports whether the route is complete enough to save, showing
        // what is missing otherwise.
        api.ok = function () {
            sync(false);
            if (localMsg) warn.scrollIntoView({block: 'center'});
            return !localMsg;
        };

        /* ---------- wiring ---------- */

        fill(original);
        raw.value = original;
        simple.hidden = mode !== 'simple';
        advanced.hidden = mode !== 'advanced';
        $f.find('.hr-mode').each(function () { this.setAttribute('aria-checked', String(this.getAttribute('data-mode') === mode)); });
        $f.on('click', '.hr-mode', function () { setMode(this.getAttribute('data-mode'), true); });
        $f.on('keydown', '.hr-mode', function (e) {
            if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
            e.preventDefault();
            setMode(mode === 'simple' ? 'advanced' : 'simple', true);
            $f.find('.hr-mode[aria-checked="true"]').focus();
        });
        $(simple).on('change input', 'input', function () { sync(true); });
        $(dir).on('blur', function () {
            // the directory as it is stored: /api becomes /api/
            var a = answer();
            if (a.kind === 'dir' && touched && slashed(a.dir)) dir.value = compose($.extend({}, a, {noregex: false}));
        });
        $(page).on('blur', function () { if (touched && page.value.trim()) page.value = slashed(page.value); });
        $(raw).on('input', function () { sync(true); });
        $(form.elements.host).on('input', function () { sync(false); });
        $(form.elements.subtree).on('change', function () { sync(false); });
        $(form.elements.scheme).on('change', schedule);
        $(exclude).on('input', schedule);
        fillRewrite(rwHidden.value);
        $(form).on('change', 'input[name="hr_rw"]', function () {
            if (this.value === 'custom' && !rwTmpl.value) rwTmpl.value = rwHidden.value;
            syncRewrite();
            var sub = $(form).find('.hr-rw-sub[data-rw="' + this.value + '"] input').get(0);
            if (sub) sub.focus();
        });
        $([rwPrefix, rwFixed, rwTmpl]).on('input', syncRewrite);
        $(rwVars).on('click', '.hr-rw-var', function () {
            // insert at the caret, keep the focus in the template
            var v = this.getAttribute('data-var'), at = rwTmpl.selectionStart != null ? rwTmpl.selectionStart : rwTmpl.value.length;
            var end = rwTmpl.selectionEnd != null ? rwTmpl.selectionEnd : at;
            rwTmpl.value = rwTmpl.value.slice(0, at) + v + rwTmpl.value.slice(end);
            rwTmpl.focus();
            rwTmpl.setSelectionRange(at + v.length, at + v.length);
            syncRewrite();
        });
        $(form.elements.priority).on('input', schedule);
        $(list).on('input', '.hr-sample-path', readSamples);
        $(list).on('click', '.hr-sample-del', function () {
            $(this).closest('.hr-sample').remove();
            readSamples();
        });
        $(q('hr_add_sample')).on('click', function () {
            var li = sampleRow('/');
            list.appendChild(li);
            readSamples();
            var input = li.querySelector('input');
            input.focus();
            input.select();
        });
        // the strings arrive later: draw the preview again in the language
        var redraw = window.internationalized;
        window.internationalized = function () {
            if (typeof redraw === 'function') redraw.apply(this, arguments);
            if (last) draw(last);
            showError();
            showRewrite();
        };
        sync(false);
    }

    var api = {parse: parse, compose: compose, bind: bind, ok: function () { return true; }};
    window.npsHostRoute = api;
})(window, jQuery);

// npsHostTls is the HTTPS part of the host forms. Two choices stand for the
// stored switches: how HTTPS is handled (decrypt and proxy HTTP, decrypt and
// relay the stream, or pass TLS through to the backend) and where the
// certificate comes from (the shared ones, an automatic one, or uploaded).
// The switches are the hidden https_just_proxy, tls_offload and auto_ssl.
var npsHostTls = (function () {
    function set(name, on) { $('input[name="' + name + '"]').val(on ? '1' : '0'); }
    function on(name) { return $('input[name="' + name + '"]').val() === '1'; }
    function show(sel, yes) { $(sel).css('display', yes ? '' : 'none'); }
    function help(sel, tag) { $(sel).attr('langtag', tag).text(listText(tag, '')); }

    function refresh() {
        var scheme = $('#scheme_select').val(), tls = scheme === 'all' || scheme === 'https';
        var mode = $('#https_mode').val(), cert = $('#cert_mode').val();
        set('https_just_proxy', mode === 'passthrough');
        set('tls_offload', mode === 'offload');
        set('auto_ssl', mode !== 'passthrough' && cert === 'auto');
        show('#auto_https, #https_mode_group', tls);
        show('#cert_mode_group', tls && mode !== 'passthrough');
        show('#cert_file, #key_file', tls && mode !== 'passthrough' && cert === 'upload');
        if (!tls || mode === 'passthrough' || cert === 'auto') $('#cert_suggestion').hide();
        help('#https_mode_help', {proxy: 'info-httpsmode-proxy', offload: 'info-httpsmode-offload', passthrough: 'info-httpsmode-passthrough'}[mode]);
        help('#cert_mode_help', {'default': 'info-certsource-default', auto: 'info-certsource-auto', upload: 'info-certsource-upload'}[cert]);
    }

    // dropping a PEM file on a certificate box reads it in
    function acceptDrop(box) {
        if (!box) return;
        box.addEventListener('dragover', function (e) { e.preventDefault(); });
        box.addEventListener('drop', function (e) {
            e.preventDefault();
            var file = e.dataTransfer.files[0];
            if (!file) return;
            var reader = new FileReader();
            reader.onload = function () { box.value = reader.result; $(box).trigger('input'); };
            reader.readAsText(file);
        });
    }

    function init() {
        var hasCert = $.trim($('#pemText').val()) || $.trim($('#pemKey').val());
        $('#https_mode').val(on('https_just_proxy') ? 'passthrough' : on('tls_offload') ? 'offload' : 'proxy');
        $('#cert_mode').val(on('auto_ssl') ? 'auto' : hasCert ? 'upload' : 'default');
        $('#https_mode, #cert_mode').selectpicker('refresh');
        $('#cert_mode').on('change', function () {
            // leaving "uploaded" drops the pasted certificate, or it would still apply
            if (this.value !== 'upload') $('#pemText, #pemKey').val('');
        });
        $('#scheme_select, #https_mode, #cert_mode').on('change', refresh);
        acceptDrop(document.getElementById('pemText'));
        acceptDrop(document.getElementById('pemKey'));
        refresh();
    }
    return {init: init, refresh: refresh};
})();
