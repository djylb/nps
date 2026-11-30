(function ($) {
    function xml2json(Xml) {
        var tempvalue, tempJson = {};
        $(Xml).each(function () {
            var tagName = ($(this).attr('id') || this.tagName);
            tempvalue = (this.childElementCount == 0) ? this.textContent : xml2json($(this).children());
            switch ($.type(tempJson[tagName])) {
                case 'undefined':
                    tempJson[tagName] = tempvalue;
                    break;
                case 'object':
                    tempJson[tagName] = Array(tempJson[tagName]);
                case 'array':
                    tempJson[tagName].push(tempvalue);
            }
        });
        return tempJson;
    }

    // Only an explicit choice from the language menu is persisted;
    // otherwise the browser preference decides on every visit.
    var LANG_KEY = 'nps-lang';

    function loadSavedLang() {
        try {
            return localStorage.getItem(LANG_KEY);
        } catch (e) {
            return null;
        }
    }

    function saveLang(lang) {
        try {
            localStorage.setItem(LANG_KEY, lang);
        } catch (e) {}
    }

    function matchBrowserLang(menu) {
        var prefs = (navigator.languages && navigator.languages.length) ? navigator.languages
            : [navigator.language || navigator.browserLanguage || ''];
        for (var i = 0; i < prefs.length; i++) {
            var pref = String(prefs[i] || '').toLowerCase();
            if (!pref) continue;
            var primary = pref.split('-')[0];
            var partial = null;
            for (var key in menu) {
                var k = key.toLowerCase();
                if (k == pref) return key;
                if (partial == null && k.split('-')[0] == primary) partial = key;
            }
            if (partial != null) return partial;
        }
        return null;
    }

    function setchartlang(langobj, chartobj) {
        if ($.type(langobj) == 'string') return langobj;
        // A translation may name more entries than the chart has.
        if (chartobj === undefined || chartobj === null) return false;
        var flag = true;
        for (key in langobj) {
            var item = key;
            children = (chartobj.hasOwnProperty(item)) ? setchartlang(langobj[item], chartobj[item]) : setchartlang(langobj[item], undefined);
            switch ($.type(children)) {
                case 'string':
                    if ($.type(chartobj[item]) != 'string') continue;
                case 'object':
                    chartobj[item] = (children['value'] || children);
                default:
                    flag = false;
            }
        }
        if (flag) {
            return {'value': (langobj[languages['current']] || langobj[languages['default']] || 'N/A')}
        }
    }

    $.fn.cloudLang = function () {
        $.ajax({
            type: 'GET',
            url: window.nps.web_base_url + '/static/page/languages.xml?v=' + (window.nps.lang_v || window.nps.version),
            dataType: 'xml',
            success: function (xml) {
                languages['content'] = xml2json($(xml).children())['content'];
                languages['menu'] = languages['content']['languages'];
                languages['default'] = languages['content']['default'];
                for (var key in languages['menu']) {
                    $('#languagemenu').next().append('<li lang="' + key + '"><a><img src="' + window.nps.web_base_url + '/static/img/flag/' + key + '.png"> ' + languages['menu'][key] + '</a></li>');
                }
                var saved = loadSavedLang();
                if (!saved || !languages['menu'].hasOwnProperty(saved)) {
                    saved = null;
                }
                languages['current'] = (saved || matchBrowserLang(languages['menu']) || languages['default']);
                $('#languagemenu').attr('lang', languages['current']);
                $('body').setLang('');

                if ($.fn.selectpicker != null) {
                    $('.selectpicker').selectpicker('refresh');
                }
            }
        });
    };

    $.fn.chooseLang = function (lang) {
        saveLang(lang);
        $('#languagemenu').attr('lang', lang);
        return this.setLang('');
    };

    $.fn.setLang = function (dom) {
        // Before the strings arrive; their arrival translates the whole page.
        if (!languages['content']) return this;
        languages['current'] = $('#languagemenu').attr('lang');
        if (dom == '') {
            $('#languagemenu span').text(' ' + languages['menu'][languages['current']]);
            if ($("#table").length > 0) $('#table').bootstrapTable('refreshOptions', {'locale': languages['current']});
        }
        $.each($(dom + ' [langtag]'), function (i, item) {
            var index = $(item).attr('langtag');
            string = languages['content'][index.toLowerCase()];
            switch ($.type(string)) {
                case 'string':
                    break;
                case 'array':
                    string = string[Math.floor((Math.random() * string.length))];
                case 'object':
                    string = (string[languages['current']] || string[languages['default']] || null);
                    break;
                default:
                    string = 'Missing language string "' + index + '"';
                    $(item).css('background-color', '#ffeeba');
            }
            if ($.type($(item).attr('placeholder')) == 'undefined') {
                // langprefix is text put before the string, such as a value it describes
                $(item).text(($(item).attr('langprefix') || '') + string);
            } else {
                $(item).attr('placeholder', string);
            }
        });

        // langtitle names a string for the title attribute of the element
        $.each($(dom + ' [langtitle]'), function (i, item) {
            var string = languages['content'][$(item).attr('langtitle').toLowerCase()];
            if ($.type(string) == 'object') string = string[languages['current']] || string[languages['default']] || null;
            if ($.type(string) == 'string') $(item).attr('title', string);
        });

        if (!$.isEmptyObject(chartdatas)) {
            setchartlang(languages['content']['charts'], chartdatas);
            for (var key in chartdatas) {
                if ($('#' + key).length == 0) continue;
                // Keep the instance the page created (it carries the page's theme).
                var dom = document.getElementById(key);
                charts[key] = echarts.getInstanceByDom(dom) || charts[key] || echarts.init(dom);
                charts[key].setOption(chartdatas[key], true);
            }
        }
        
        if(window.hasOwnProperty('internationalized')){
            internationalized(languages['current']);
        }
    }

})(jQuery);

(function () {
    var KEY = 'nps-theme';
    var html = document.documentElement;
    var saved = null;

    try {
        saved = localStorage.getItem(KEY);
    } catch (e) {}

    function setThemeAttr(mode) {
        if (mode === 'dark') html.setAttribute('theme', 'dark-mode');
        else html.removeAttribute('theme');
    }

    if (saved === 'dark' || saved === 'light') {
        setThemeAttr(saved);
    } else {
        var mql = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)');
        setThemeAttr(mql && mql.matches ? 'dark' : 'light');

        if (mql) {
            var onChange = function (e) { setThemeAttr(e.matches ? 'dark' : 'light'); };
            if (mql.addEventListener) mql.addEventListener('change', onChange);
            else if (mql.addListener) mql.addListener(onChange);
        }
    }
})();

$(document).ready(function () {
    const icon = document.querySelector('#theme-toggle i');

    function syncIconFromHtmlTheme() {
        const isDark = document.documentElement.getAttribute('theme') === 'dark-mode';
        if (icon) {
            icon.classList.toggle('fa-sun',  isDark);
            icon.classList.toggle('fa-moon', !isDark);
        }
    }

    syncIconFromHtmlTheme();

    new MutationObserver(syncIconFromHtmlTheme).observe(document.documentElement, {
        attributes: true,
        attributeFilter: ['theme']
    });

    $('body').cloudLang();
    $('body').on('click', 'li[lang]', function () {
        $('body').chooseLang($(this).attr('lang'));
    });
});

var languages = {};
var charts = {};
var chartdatas = {};
var submitLocks = [];

function langreply(langstr) {
    langstr = (langstr == null) ? '' : String(langstr);
    var replies = (languages['content'] && languages['content']['reply']) || {};
    var langobj = replies[langstr.replace(/[\s,.?]*/g, "").toLowerCase()];
    if ($.type(langobj) == 'undefined') return langstr
    langobj = (langobj[languages['current']] || langobj[languages['default']] || langstr);
    return langobj
}

function goback() {
    history.back();
}

// A submission is locked per form (all of its buttons) or, outside a form,
// per clicked element, so repeated clicks cannot send the same request twice.
// The lock is released on failure; on success it stays until the page
// navigates away or reloads.
function submitScope(trigger) {
    var $trigger = $(trigger || (window.event && window.event.currentTarget) || []);
    var $form = $trigger.closest('form');
    if ($form.length) return {scope: $form, controls: $form.find('button')};
    if ($trigger.length) return {scope: $trigger, controls: $trigger};
    return {scope: $(document), controls: $()};
}

function lockSubmit(lock) {
    lock.scope.data('submitting', true);
    lock.controls.prop('disabled', true).addClass('disabled');
    submitLocks.push(lock);
}

function unlockSubmit(lock) {
    lock.scope.removeData('submitting');
    lock.controls.prop('disabled', false).removeClass('disabled');
    var idx = submitLocks.indexOf(lock);
    if (idx >= 0) submitLocks.splice(idx, 1);
}

// A page restored from the back/forward cache must not keep stale locks.
$(window).on('pageshow', function (e) {
    if (e.originalEvent && e.originalEvent.persisted) {
        $.each(submitLocks.slice(), function (i, lock) {
            unlockSubmit(lock);
        });
    }
});

// Offers an existing certificate for the name typed in a domain form, unless
// the form has a certificate or does not terminate TLS with one.
function initCertSuggestion(url, excludeId) {
    var notice = $('#cert_suggestion'), current = null, timer = null, token = 0;
    function hide() {
        token++;
        current = null;
        notice.hide();
    }
    function refresh() {
        var host = $.trim($("input[name='host']").val());
        var scheme = $('#scheme_select').val();
        if (!host || (scheme !== 'all' && scheme !== 'https') || $('#https_mode').val() === 'passthrough'
            || $('#cert_mode').val() === 'auto' || $.trim($('#pemText').val()) || $.trim($('#pemKey').val())) {
            hide();
            return;
        }
        var mine = ++token;
        $.post(url, {host: host, exclude_id: excludeId, client_id: $("[name='client_id']").val()}).done(function (res) {
            if (mine !== token) return;
            if (!res || res.code !== 1 || !res.data) {
                hide();
                return;
            }
            current = res.data;
            var location = current.source_location && current.source_location !== '/' ? current.source_location : '';
            $('#cert_suggestion_source').text(current.source_host + location);
            notice.show().closest('details').prop('open', true);
        }).fail(function () {
            if (mine === token) hide();
        });
    }
    function schedule() {
        clearTimeout(timer);
        timer = setTimeout(refresh, 300);
    }
    $("input[name='host'], #pemText, #pemKey").on('input', schedule);
    $("#scheme_select, #https_mode, #cert_mode, [name='client_id']").on('change', schedule);
    $('#cert_suggestion_apply').on('click', function () {
        if (!current) return;
        $('#cert_mode').selectpicker('val', 'upload').trigger('change');
        $('#pemText').val(current.cert_file);
        $('#pemKey').val(current.key_file);
        hide();
    });
    refresh();
}

// submitform sends an action; the risky ones ask first, naming subject (the
// entry it acts on) when the caller gives one.
function submitform(action, url, postdata, trigger, subject) {
    var lock = submitScope(trigger);
    if (lock.scope.data('submitting')) return;
    var reload = false, ask = false;
    switch (action) {
        case 'turn':
        case 'clear':
        case 'delete':
        case 'update':
        case 'kick':
            ask = true;
        case 'start':
        case 'stop':
        case 'global':
            reload = true;
        case 'add':
        case 'edit':
            break;
        default:
            return;
    }
    if (ask) {
        var langobj = languages['content']['confirm'][action];
        var question = (langobj && (langobj[languages['current']] || langobj[languages['default']])) || 'Are you sure you want to ' + action + ' it?';
        npsConfirm(question, function () { sendForm(action, url, postdata, lock, reload); }, {subject: subject, danger: action === 'delete'});
        return;
    }
    if (lock.scope.is('form') && (action === 'add' || action === 'edit') && !npsCheckRequired(lock.scope)) return;
    sendForm(action, url, postdata, lock, reload);
}

function sendForm(action, url, postdata, lock, reload) {
    $.each(postdata, function (i, v) {
        if (v['value']) {
            v['value'] = v['value'].trim();
        }
    });
    lockSubmit(lock);
    var succeeded = false;
    $.ajax({
        type: "POST",
        url: url,
        data: postdata,
        success: function (res) {
            if (res && res.status) {
                succeeded = true;
                // a page may take over a save that came back with a warning
                if (res.warn && !reload && typeof window.npsSaveWarn === 'function' && window.npsSaveWarn(res)) return;
                var msg = langreply(res.msg);
                if (res.warn) msg += ', ' + langreply(res.warn);
                npsFormSaved();
                var type = res.warn ? 'warning' : 'success';
                if (reload && action !== 'global' && typeof window.npsRefresh === 'function') {
                    // a list action: the list reloads its rows in place
                    unlockSubmit(lock);
                    showMsg(msg, type, res.warn ? 6000 : 1000);
                    window.npsRefresh();
                } else if (reload) {
                    showMsg(msg, type, 1000, function () { document.location.reload(); });
                } else if (res.warn) {
                    // saved with a warning: it is read here before leaving
                    npsConfirm(msg, npsLeave, {notice: true});
                } else if (action === 'add' && res.id && typeof window.npsAddedURL === 'function' && window.npsAddedURL(res.id)) {
                    // a page may send a new entry on to its next step
                    npsFlash(msg, type);
                    window.location.replace(window.npsAddedURL(res.id));
                } else {
                    npsFlash(msg, type);
                    npsLeave();
                }
            } else {
                // a list puts back what an optimistic switch showed
                if (reload && typeof window.npsRefresh === 'function') window.npsRefresh();
                var field = lock.scope.is('form') && npsErrorField(res && res.msg);
                if (field && npsMarkField(lock.scope, field, langreply(res.msg))) return;
                showMsg(langreply(res && res.msg), 'error', 5000);
            }
        },
        error: function (xhr, textStatus) {
            showMsg(langreply(xhr.statusText || textStatus || 'error'), 'error', 5000);
        },
        complete: function () {
            if (!succeeded) unlockSubmit(lock);
        }
    });
}

// listText is a translated string, or fallback before the strings arrive.
function listText(id, fallback) {
    var entry = window.languages && languages.content && languages.content[id];
    return entry && (entry[languages.current] || entry[languages.default]) || fallback;
}

// listBatchQuestion is the confirmation of a batch action.
function listBatchQuestion(kind, action, label, count) {
    var question = listText('info-batchconfirm', 'Apply {action} to {count} selected entries?')
        .replace('{action}', label).replace('{count}', count);
    if (kind === 'client' && action === 'delete') question += '\n' + listText('info-batchdeleteclient', 'Deleting clients also deletes their tunnels and domains.');
    return question;
}

// runListBatch applies action (start, stop, clear, delete) to rows through
// the single-row APIs and their authorization checks: one request at a time,
// never retried after an ambiguous timeout. progress(done, total) reports
// each request; finish(message, failed) gets the summary.
function runListBatch(kind, baseURL, action, rows, progress, finish) {
    var seen = {};
    rows = rows.filter(function (row) {
        var id = Number(row.Id);
        if (!Number.isSafeInteger(id) || id === 0 || seen[id]) return false;
        return (seen[id] = true);
    });
    var completed = 0, succeeded = 0, failures = [];
    function next() {
        if (completed === rows.length) {
            var message = listText('info-batchresult', 'Succeeded: {success}; failed: {failed}')
                .replace('{success}', succeeded).replace('{failed}', failures.length);
            if (failures.length) message += '\n' + failures.slice(0, 20).join('\n');
            finish(message, failures.length > 0);
            return;
        }
        var row = rows[completed], id = Number(row.Id), data = {id: id}, endpoint;
        // Starting an already running tunnel must not restart its listener
        // and disconnect sessions merely because the user selected all rows.
        var settled = action === 'start' && (kind === 'tunnel' ? row.RunStatus === true :
            kind === 'host' ? row.IsClose === false : row.Status === true);
        if (settled) {
            succeeded++;
            completed++;
            setTimeout(next, 0);
            return;
        }
        if (kind === 'client') {
            endpoint = action === 'delete' ? '/client/del' : action === 'clear' ? '/client/clear' : '/client/changestatus';
            if (action === 'start' || action === 'stop') data.status = action === 'start' ? 1 : 0;
        } else if (kind === 'host') {
            endpoint = '/index/' + ({start: 'starthost', stop: 'stophost', clear: 'clearhost', delete: 'delhost'})[action];
        } else {
            endpoint = '/index/' + ({start: 'start', stop: 'stop', clear: 'clear', delete: 'del'})[action];
        }
        if (action === 'clear') data.mode = 'flow';
        progress(completed + 1, rows.length);
        $.ajax({type: 'POST', url: baseURL + endpoint, data: data, timeout: 20000,
            success: function (res) {
                if (res && res.status) succeeded++;
                else failures.push('#' + id + ': ' + langreply(res && res.msg || 'error'));
            },
            error: function (xhr, status) { failures.push('#' + id + ': ' + (xhr.statusText || status || 'error')); },
            complete: function () { completed++; next(); }
        });
    }
    next();
}

// showBatchResult shows the summary of runListBatch.
function showBatchResult(message, failed) {
    showMsg($('<div>').text(message).html().replace(/\n/g, '<br>'), failed ? 'error' : 'success', failed ? 10000 : 2000);
}

// initListBatch adds the batch bar of the lists to a bootstrap-table list:
// it shows once rows are checked, with the count and one button per action,
// the same bar the domain list shows in its select mode. Selection is
// page-local.
function initListBatch(kind, baseURL) {
    var table = $('#table'), toolbar = $('#toolbar');
    if (!toolbar.length) return;
    toolbar.addClass('resource-list-toolbar');
    var bar = $('<div class="nps-batchbar" hidden><span class="nps-batch-count" aria-live="polite"></span>'
        + '<span class="nps-batch-actions"></span></div>');
    [['start', 'word-start'], ['stop', 'word-stop'], ['clear', 'word-clearflow'], ['delete', 'word-delete']].forEach(function (item) {
        bar.find('.nps-batch-actions').append($('<button type="button" class="nps-btn nps-btn-small"></button>')
            .toggleClass('nps-danger', item[0] === 'delete').attr('data-batch', item[0])
            .append($('<span></span>').attr('langtag', item[1])));
    });
    var count = bar.find('.nps-batch-count');
    toolbar.append(bar);
    var busy = false;
    function update() {
        var n = table.bootstrapTable('getSelections').length;
        if (!busy) count.text(listText('info-selectedcount', '{count} selected').replace('{count}', n));
        bar.prop('hidden', !n && !busy);
        bar.find('[data-batch]').prop('disabled', busy || !n);
    }
    function reset() {
        if (!busy) table.bootstrapTable('uncheckAll');
        update();
    }
    table.on('check.bs.table uncheck.bs.table check-all.bs.table uncheck-all.bs.table', update);
    table.on('page-change.bs.table search.bs.table sort.bs.table load-success.bs.table', reset);
    table.on('post-body.bs.table', update);
    bar.on('click', '[data-batch]', function () {
        if (busy) return;
        var action = this.getAttribute('data-batch');
        var selected = table.bootstrapTable('getSelections');
        if (!selected.length) return;
        var label = $(this).text().trim();
        npsConfirm(listBatchQuestion(kind, action, label, selected.length), function () { runBatch(action, selected); }, {danger: action === 'delete'});
    });
    function runBatch(action, selected) {
        busy = true;
        var box = table.closest('.ibox');
        box.attr('aria-busy', 'true').addClass('list-batch-running');
        update();
        runListBatch(kind, baseURL, action, selected, function (done, total) {
            count.text(listText('info-batchprogress', 'Processing: {done}/{total}').replace('{done}', done).replace('{total}', total));
        }, function (message, failed) {
            busy = false;
            box.removeAttr('aria-busy').removeClass('list-batch-running');
            table.bootstrapTable('uncheckAll');
            table.bootstrapTable('refresh', {silent: true});
            update();
            showBatchResult(message, failed);
        });
    }
    update();
    $('body').setLang('.nps-batchbar');
}

// actualFlow estimates the traffic a flow costs the server: nps counts the
// visitor side once each way, and every byte also crosses the link to the
// client, so the total is doubled.
function actualFlow(flow) {
    return flow ? (flow.InletFlow + flow.ExportFlow) * 2 : 0;
}

// flowRemain returns what is left of a flow's limit, which counts the
// in/out traffic or, for a client with flow_limit_type=actual, the actual
// usage.
function flowRemain(flow, isClient) {
    if (!flow) return 0;
    var used = (isClient && window.nps && window.nps.flow_limit_actual) ? actualFlow(flow) : flow.InletFlow + flow.ExportFlow;
    return flow.FlowLimit * 1024 * 1024 - used;
}

function changeunit(limit) {
    const sign = limit < 0 ? "-" : "";
    const abs = Math.abs(limit);
    let size = "";
    if (abs < 0.1 * 1024) {
        size = abs.toFixed(2) + "B";
    } else if (abs < 0.1 * 1024 * 1024) {
        size = (abs / 1024).toFixed(2) + "KB";
    } else if (abs < 0.1 * 1024 * 1024 * 1024) {
        size = (abs / (1024 * 1024)).toFixed(2) + "MB";
    } else if (abs < 0.1 * 1024 * 1024 * 1024 * 1024) {
        size = (abs / (1024 * 1024 * 1024)).toFixed(2) + "GB";
    } else {
        size = (abs / (1024 * 1024 * 1024 * 1024)).toFixed(2) + "TB";
    }

    const idx = size.indexOf(".");
    const dec = size.substr(idx + 1, 2);
    if (dec === "00") {
        size = size.substring(0, idx) + size.substr(idx + 3);
    }
    return sign + size;
}

// timeLimitText shows an expiry time, or "unlimited" when none is set (zero time).
function timeLimitText(value) {
    if (!value || String(value).indexOf('0001-01-01') === 0) return '<span langtag="word-timeunlimited"></span>';
    return escapeHtml(String(value));
}

function getRemainingTime(str){
  if(str==='0001-01-01T00:00:00Z') return {totalMs:Infinity,days:Infinity,hours:Infinity,minutes:Infinity,seconds:Infinity,formatted:'∞'};
  const exp = new Date(str), diff = exp - Date.now();
  if(diff <= 0) return {totalMs:0,days:0,hours:0,minutes:0,seconds:0,formatted:'0'};
  const s       = Math.floor(diff/1e3),
        days    = Math.floor(s/86400),
        hours   = Math.floor((s%86400)/3600),
        minutes = Math.floor((s%3600)/60),
        seconds = s%60,
        parts   = [days?days+'d':null,hours?hours+'h':null,minutes?minutes+'m':null,seconds+'s'].filter(Boolean),
        formatted = parts.slice(0,2).join(' ');
  return {totalMs:diff,days,hours,minutes,seconds,formatted};
}

function oCopy(obj){
    var tempInput = document.createElement("input");
    document.body.appendChild(tempInput);
    tempInput.value = obj.innerText || obj.textContent;
    tempInput.select();
    document.execCommand('copy');
    document.body.removeChild(tempInput);
    showMsg(langreply('Copied'));
}

// npcLink puts the vkey into a launch link of the page ("npc://@host:port?..."),
// percent-encoded so that it stays one word inside the quotes of a command.
function npcLink(link, vkey) {
    var key = encodeURIComponent(vkey).replace(/[!'()*]/g, function (c) {
        return '%' + c.charCodeAt(0).toString(16).toUpperCase();
    });
    return link.replace('npc://@', 'npc://' + key + '@');
}

function copyText(text) {
    const textarea = document.createElement("textarea");
    textarea.value = text;
    document.body.appendChild(textarea);
    textarea.select();
    document.execCommand("copy");
    document.body.removeChild(textarea);
    showMsg(langreply('Copied'));
}

function showMsg(text, type = 'success', dur = 1500, cb) {
    var old = document.getElementById('wangmarket_loading');
    if (old) old.parentNode.removeChild(old);
    var isLong = text && text.length > 5;

    var svg;
    if (type === 'error' || type === 'warning') {
        svg = '<svg style="width:3rem;height:3rem;padding:1rem;box-sizing:content-box;" viewBox="0 0 1024 1024" xmlns="http://www.w3.org/2000/svg"><path d="M696.832 326.656c-12.8-12.8-33.28-12.8-46.08 0L512 465.92 373.248 327.168c-12.8-12.8-33.28-12.8-46.08 0s-12.8 33.28 0 46.08L466.432 512l-139.264 139.264c-12.8 12.8-12.8 33.28 0 46.08s33.28 12.8 46.08 0L512 558.08l138.752 139.264c12.288 12.8 32.768 12.8 45.568 0.512l0.512-0.512c12.8-12.8 12.8-33.28 0-45.568L557.568 512l139.264-139.264c12.8-12.8 12.8-33.28 0-46.08 0 0.512 0 0 0 0zM512 51.2c-254.464 0-460.8 206.336-460.8 460.8s206.336 460.8 460.8 460.8 460.8-206.336 460.8-460.8-206.336-460.8-460.8-460.8z m280.064 740.864c-74.24 74.24-175.104 116.224-280.064 115.712-104.96 0-205.824-41.472-280.064-115.712S115.712 616.96 115.712 512s41.472-205.824 116.224-280.064C306.176 157.696 407.04 115.712 512 116.224c104.96 0 205.824 41.472 280.064 116.224 74.24 74.24 116.224 175.104 115.712 280.064 0.512 104.448-41.472 205.312-115.712 279.552z" fill="#ffffff"></path></svg>';
    } else if (type === 'success') {
        svg = '<svg style="width:3rem;height:3rem;padding:1rem;box-sizing:content-box;" viewBox="0 0 1024 1024"><path d="M384 887.456L25.6 529.056 145.056 409.6 384 648.544 878.944 153.6 998.4 273.056z" fill="#ffffff"/></svg>';;
    } else {
        svg = '<img style="width:3rem;height:3rem;padding:1rem;box-sizing:content-box;" src="data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjAgMCAzMiAzMiIgd2lkdGg9IjY0IiBoZWlnaHQ9IjY0IiBmaWxsPSIjRjlGOUY5Ij4KICA8Y2lyY2xlIGN4PSIxNiIgY3k9IjMiIHI9IjAiPgogICAgPGFuaW1hdGUgYXR0cmlidXRlTmFtZT0iciIgdmFsdWVzPSIwOzM7MDswIiBkdXI9IjFzIiByZXBlYXRDb3VudD0iaW5kZWZpbml0ZSIgYmVnaW49IjAiIGtleVNwbGluZXM9IjAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44IiBjYWxjTW9kZT0ic3BsaW5lIiAvPgogIDwvY2lyY2xlPgogIDxjaXJjbGUgdHJhbnNmb3JtPSJyb3RhdGUoNDUgMTYgMTYpIiBjeD0iMTYiIGN5PSIzIiByPSIwIj4KICAgIDxhbmltYXRlIGF0dHJpYnV0ZU5hbWU9InIiIHZhbHVlcz0iMDszOzA7MCIgZHVyPSIxcyIgcmVwZWF0Q291bnQ9ImluZGVmaW5pdGUiIGJlZ2luPSIwLjEyNXMiIGtleVNwbGluZXM9IjAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44IiBjYWxjTW9kZT0ic3BsaW5lIiAvPgogIDwvY2lyY2xlPgogIDxjaXJjbGUgdHJhbnNmb3JtPSJyb3RhdGUoOTAgMTYgMTYpIiBjeD0iMTYiIGN5PSIzIiByPSIwIj4KICAgIDxhbmltYXRlIGF0dHJpYnV0ZU5hbWU9InIiIHZhbHVlcz0iMDszOzA7MCIgZHVyPSIxcyIgcmVwZWF0Q291bnQ9ImluZGVmaW5pdGUiIGJlZ2luPSIwLjI1cyIga2V5U3BsaW5lcz0iMC4yIDAuMiAwLjQgMC44OzAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjgiIGNhbGNNb2RlPSJzcGxpbmUiIC8+CiAgPC9jaXJjbGU+CiAgPGNpcmNsZSB0cmFuc2Zvcm09InJvdGF0ZSgxMzUgMTYgMTYpIiBjeD0iMTYiIGN5PSIzIiByPSIwIj4KICAgIDxhbmltYXRlIGF0dHJpYnV0ZU5hbWU9InIiIHZhbHVlcz0iMDszOzA7MCIgZHVyPSIxcyIgcmVwZWF0Q291bnQ9ImluZGVmaW5pdGUiIGJlZ2luPSIwLjM3NXMiIGtleVNwbGluZXM9IjAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44IiBjYWxjTW9kZT0ic3BsaW5lIiAvPgogIDwvY2lyY2xlPgogIDxjaXJjbGUgdHJhbnNmb3JtPSJyb3RhdGUoMTgwIDE2IDE2KSIgY3g9IjE2IiBjeT0iMyIgcj0iMCI+CiAgICA8YW5pbWF0ZSBhdHRyaWJ1dGVOYW1lPSJyIiB2YWx1ZXM9IjA7MzswOzAiIGR1cj0iMXMiIHJlcGVhdENvdW50PSJpbmRlZmluaXRlIiBiZWdpbj0iMC41cyIga2V5U3BsaW5lcz0iMC4yIDAuMiAwLjQgMC44OzAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjgiIGNhbGNNb2RlPSJzcGxpbmUiIC8+CiAgPC9jaXJjbGU+CiAgPGNpcmNsZSB0cmFuc2Zvcm09InJvdGF0ZSgyMjUgMTYgMTYpIiBjeD0iMTYiIGN5PSIzIiByPSIwIj4KICAgIDxhbmltYXRlIGF0dHJpYnV0ZU5hbWU9InIiIHZhbHVlcz0iMDszOzA7MCIgZHVyPSIxcyIgcmVwZWF0Q291bnQ9ImluZGVmaW5pdGUiIGJlZ2luPSIwLjYyNXMiIGtleVNwbGluZXM9IjAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44IiBjYWxjTW9kZT0ic3BsaW5lIiAvPgogIDwvY2lyY2xlPgogIDxjaXJjbGUgdHJhbnNmb3JtPSJyb3RhdGUoMjcwIDE2IDE2KSIgY3g9IjE2IiBjeT0iMyIgcj0iMCI+CiAgICA8YW5pbWF0ZSBhdHRyaWJ1dGVOYW1lPSJyIiB2YWx1ZXM9IjA7MzswOzAiIGR1cj0iMXMiIHJlcGVhdENvdW50PSJpbmRlZmluaXRlIiBiZWdpbj0iMC43NXMiIGtleVNwbGluZXM9IjAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44IiBjYWxjTW9kZT0ic3BsaW5lIiAvPgogIDwvY2lyY2xlPgogIDxjaXJjbGUgdHJhbnNmb3JtPSJyb3RhdGUoMzE1IDE2IDE2KSIgY3g9IjE2IiBjeT0iMyIgcj0iMCI+CiAgICA8YW5pbWF0ZSBhdHRyaWJ1dGVOYW1lPSJyIiB2YWx1ZXM9IjA7MzswOzAiIGR1cj0iMXMiIHJlcGVhdENvdW50PSJpbmRlZmluaXRlIiBiZWdpbj0iMC44NzVzIiBrZXlTcGxpbmVzPSIwLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44OzAuMiAwLjIgMC40IDAuOCIgY2FsY01vZGU9InNwbGluZSIgLz4KICA8L2NpcmNsZT4KICA8Y2lyY2xlIHRyYW5zZm9ybT0icm90YXRlKDE4MCAxNiAxNikiIGN4PSIxNiIgY3k9IjMiIHI9IjAiPgogICAgPGFuaW1hdGUgYXR0cmlidXRlTmFtZT0iciIgdmFsdWVzPSIwOzM7MDswIiBkdXI9IjFzIiByZXBlYXRDb3VudD0iaW5kZWZpbml0ZSIgYmVnaW49IjAuNXMiIGtleVNwbGluZXM9IjAuMiAwLjIgMC40IDAuODswLjIgMC4yIDAuNCAwLjg7MC4yIDAuMiAwLjQgMC44IiBjYWxjTW9kZT0ic3BsaW5lIiAvPgogIDwvY2lyY2xlPgo8L3N2Zz4K" />';
    }

    var clickable = (type === 'error' || type === 'warning' || type === 'success');
    var w = document.createElement('div');
    w.id = 'wangmarket_loading';
    // the overlay lets clicks through; only the message itself takes them
    w.style = 'position:fixed;top:0;z-index: 2147483647;width:100%;height:100%;display:flex;flex-direction:column;justify-content:center;align-items:center;pointer-events:none';
    w.innerHTML =
      '<div id="loading">'
        +'<div id="loading_box" style="pointer-events:auto;background-color:#2e2d3c;border-radius:0.3rem;opacity:0.8;min-width:6rem;min-height:4.8rem;max-width:20rem;display:flex;flex-wrap:wrap;align-items:center;'
          +(!isLong? 'flex-direction:column;':'') + (clickable ? 'cursor:pointer;' : '') +'">'
          +'<div style="display:flex;">'+svg+'</div>'
          +'<div style="font-size:1rem;box-sizing:border-box;color:white;flex:1;padding:1rem;'+(!isLong? 'padding-top:0;':'')+'">'
            + text +
          '</div>'
        +'</div>'
      +'</div>';
    document.body.appendChild(w);

    var timer = setTimeout(function(){
        if (w && w.parentNode) {
            w.parentNode.removeChild(w);
        }
        if (typeof cb === 'function') cb();
    }, dur);

    if (clickable) {
      var box = document.getElementById('loading_box');
      if (box) {
        box.addEventListener('click', function () {
          clearTimeout(timer);
          if (w && w.parentNode) {
            w.parentNode.removeChild(w);
          }
          if (typeof cb === 'function') cb();
        }, { once: true, passive: true });
      }
    }
}

function toggleTheme() {
    const html = document.documentElement;
    const icon = document.querySelector('#theme-toggle i');
    const isDark = html.getAttribute('theme') === 'dark-mode';

    if (isDark) {
        html.removeAttribute('theme');
        icon.classList.remove('fa-sun');
        icon.classList.add('fa-moon');
        localStorage.setItem('nps-theme', 'light');
    } else {
        html.setAttribute('theme', 'dark-mode');
        icon.classList.remove('fa-moon');
        icon.classList.add('fa-sun');
        localStorage.setItem('nps-theme', 'dark');
    }
}

// npsClearLocal empties the page settings this browser keeps for the site:
// the column choice, sort and page size of the lists (nps.list.columns.*
// and the bootstrap-table keys <table>.bs.table.*), and the sidebar layout.
// Keys named in keep stay; logout keeps none.
function npsClearLocal(keep) {
    try {
        var kept = {};
        (keep || []).forEach(function (key) {
            var value = localStorage.getItem(key);
            if (value !== null) kept[key] = value;
        });
        localStorage.clear();
        Object.keys(kept).forEach(function (key) { localStorage.setItem(key, kept[key]); });
    } catch (e) { /* storage unavailable: nothing was saved */ }
}

// resetPageSettings restores the default page settings after a confirmation.
// The theme and the language are kept, and so is the sign-in (not stored here).
function resetPageSettings() {
    var entry = languages.content && languages.content['info-resetpageconfirm'];
    var question = entry && (entry[languages.current] || entry[languages.default]) ||
        'Clear the page settings saved in this browser and restore the defaults? Theme, language and sign-in are kept.';
    npsConfirm(question, function () {
        npsClearLocal(['nps-theme', 'nps-lang']);
        location.reload();
    });
}

// accessListDetail summarizes source access lists without expanding their rules.
function accessListDetail(row) {
    var list = function (items) {
        return '<span langtag="word-' + (items && items.length ? 'yes' : 'no') + '"></span>';
    };
    return detailItem('word-iplistpriority', '<span langtag="' + (row.IpListPriority === 1 ? 'word-allowfirst' : 'word-denyfirst') + '"></span>')
        + detailItem('word-blackiplist', list(row.BlackIpList))
        + detailItem('word-whiteiplist', list(row.WhiteIpList))
        + detailItem('word-registeredonly', '<span langtag="word-' + (row.RegisteredOnly ? 'yes' : 'no') + '"></span>');
}

function escapeHtml(str) {
    return String(str).replace(/[&<>"']/g, function (s) {
        return ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'})[s];
    });
}

function getBridgeMode(data) {
    if (typeof data !== 'string') return '';
    const parts = data.split(',', 2);
    const first = parts[0] || '';
    const second = parts[1] || '';
    const escapedFirst = escapeHtml(first).toUpperCase();
    const escapedSecond = escapeHtml(second).toUpperCase();
    if (!second || first === second) {
        return escapedFirst;
    }
    return escapedSecond + ' → ' + escapedFirst;
}

// A closed details element still submits its controls. Only hide categories
// whose fields are all hidden for the selected tunnel or domain mode.
function refreshResourceSections(form) {
    $(form).find('.resource-section').each(function () {
        this.hidden = !$(this).find('.form-group').toArray().some(function (group) {
            return group.style.display !== 'none';
        });
    });
    $(form).find('.resource-form-tools').toggle(
        $(form).find('details.resource-advanced:not([hidden])').length > 0
    );
}

// Collapsible groups are keyed by data-section. This map is the only place that
// decides which of them start open for a tunnel type (or "domain" for domain
// pages); every group not listed starts collapsed.
var resourceSectionDefaults = {
    tcp: [],
    udp: [],
    mixProxy: ['auth'],
    secret: ['acl'],
    domain: ['tls']
};

// True when a control holds something other than empty, zero or its first
// option (the default state of a collapsible field), or other than its
// data-default when the field declares one.
function resourceControlIsCustom(el) {
    var type = (el.type || '').toLowerCase();
    if (type === 'checkbox' || type === 'radio') return el.checked;
    if (el.tagName === 'SELECT') return el.selectedIndex > 0;
    var v = $.trim(el.value);
    if (el.hasAttribute('data-default')) return v !== el.getAttribute('data-default');
    return v !== '' && v !== '0';
}

// True when a visible field of the group differs from its default, so an
// effective setting is never hidden inside a collapsed group.
function resourceSectionHasCustomValue(section) {
    return $(section).find('input[name], select[name], textarea[name]').toArray().some(function (el) {
        if (el.type === 'hidden' || el.type === 'button' || el.type === 'submit') return false;
        for (var node = el; node && node !== section; node = node.parentNode) {
            if (node.style && node.style.display === 'none') return false;
        }
        return resourceControlIsCustom(el);
    });
}

// Apply the default expansion for a tunnel type. With keepCustom (edit pages),
// groups holding non-default values open as well. It runs on page load and on
// type changes only, so a group the user opened or closed stays as left.
function applyResourceSectionDefaults(form, kind, keepCustom) {
    var open = resourceSectionDefaults[kind] || [];
    $(form).find('details.resource-advanced[data-section]').each(function () {
        this.open = open.indexOf(this.dataset.section) >= 0
            || (!!keepCustom && resourceSectionHasCustomValue(this));
    });
}

function setResourceSectionsExpanded(form, expanded) {
    $(form).find('details.resource-advanced:not([hidden])').prop('open', expanded);
}

// Entry details are one grid of titled sections holding name/value pairs;
// every list builds them with these helpers. A wide section spans the grid
// for blocks such as commands or pipe tables.
function detailItem(label, value) {
    return '<div class="nps-kv"><dt langtag="' + escapeHtml(label) + '"></dt><dd>' + value + '</dd></div>';
}

function detailSection(title, items, wide) {
    if (!items) return '';
    return '<section' + (wide ? ' class="nps-detail-wide"' : '') + '><h4 langtag="' + escapeHtml(title) + '"></h4>'
        + (wide ? '<div>' + items + '</div>' : '<dl>' + items + '</dl>') + '</section>';
}

function detailGrid(sections) {
    return '<div class="nps-detail">' + sections + '</div>';
}

// npsConfirm asks in the page's own dialog and calls onOk only on OK.
// opts.subject names the entry the action touches; opts.danger marks a
// deletion. Escape, Cancel or a click outside answer no.
function npsConfirm(question, onOk, opts) {
    opts = opts || {};
    var dlg = document.getElementById('nps-confirm');
    if (!dlg) {
        dlg = document.createElement('dialog');
        dlg.id = 'nps-confirm';
        dlg.className = 'nps-confirm';
        dlg.innerHTML = '<form method="dialog"><p class="nps-confirm-q"></p><p class="nps-confirm-subject"></p>'
            + '<div class="nps-confirm-actions"><button value="no" class="nps-btn" type="submit" langtag="word-cancel"></button>'
            + '<button value="yes" class="nps-btn nps-btn-primary" type="submit" langtag="word-ok"></button></div></form>';
        document.body.appendChild(dlg);
        dlg.addEventListener('click', function (e) { if (e.target === dlg) dlg.close('no'); });
        $('body').setLang('#nps-confirm');
    }
    $(dlg).find('.nps-confirm-q').text(question);
    $(dlg).find('.nps-confirm-subject').text(opts.subject || '').toggle(!!opts.subject);
    $(dlg).find('button[value=yes]').toggleClass('nps-danger', !!opts.danger).toggleClass('nps-btn-primary', !opts.danger);
    $(dlg).find('button[value=no]').toggle(!opts.notice);
    dlg.returnValue = '';
    // a notice has no "no": any way of closing it goes on
    dlg.onclose = function () { if (opts.notice || dlg.returnValue === 'yes') onOk(); };
    dlg.showModal();
    $(dlg).find('button[value=' + (opts.danger && !opts.notice ? 'no' : 'yes') + ']').trigger('focus');
}

// Edit forms: the save bar stays in reach, Ctrl/Cmd+Enter saves, and
// leaving with unsaved changes asks first. The form state is taken at the
// first user interaction, after the page has filled its fields.
var npsFormLeaving = false;
function npsFormSaved() { npsFormLeaving = true; }
$(function () {
    var form = $('form.resource-form, form.global-form').first();
    if (!form.length) return;
    var save = form.find('.btn-success').first();
    if (!save.length) return;
    save.closest('.form-group').addClass('nps-form-actions');
    var start = null;
    // only the user's own input counts: page scripts focus and fill fields too
    form.on('focusin mousedown keydown', function (e) {
        if (start === null && e.originalEvent && e.originalEvent.isTrusted) start = form.serialize();
    });
    form.on('keydown', function (e) {
        if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); save[0].click(); }
    });
    window.addEventListener('beforeunload', function (e) {
        if (npsFormLeaving || start === null || form.serialize() === start) return;
        e.preventDefault();
        e.returnValue = '';
    });
});

// Lift the no-animation guard once the page has laid itself out.
$(window).on('load', function () {
    requestAnimationFrame(function () { requestAnimationFrame(function () { $('body').removeClass('nps-preload'); }); });
});

// A yes/no choice in a form is a switch: the select stays as the form value
// (its name, value and change handlers are untouched) and is hidden behind
// a switch button. Code that sets the select's value without a change event
// triggers 'nps:sync' on it.
function npsYesNoSwitches(root) {
    $(root).find('select').each(function () {
        var sel = $(this), opts = sel.find('option');
        var yes = opts.filter('[langtag="word-yes"]'), no = opts.filter('[langtag="word-no"]');
        if (opts.length !== 2 || !yes.length || !no.length || sel.data('npsSwitch')) return;
        var label = sel.closest('.form-group').find('label').first();
        var btn = $('<button type="button" class="nps-switch nps-form-switch" role="switch"></button>');
        if (label.attr('langtag')) btn.attr('aria-labelledby', label.attr('id') || label.attr('id', 'lbl-' + sel.attr('name')).attr('id'));
        function sync() { btn.attr('aria-checked', sel.val() === yes.val() ? 'true' : 'false'); }
        btn.on('click', function () { sel.val(sel.val() === yes.val() ? no.val() : yes.val()).trigger('change'); });
        sel.on('change nps:sync', sync);
        // bootstrap-select may have wrapped it already
        if (sel.parent().hasClass('bootstrap-select') && $.fn.selectpicker) sel.selectpicker('destroy');
        sel.removeClass('selectpicker').data('npsSwitch', true).hide().after(btn);
        sync();
    });
}
$(function () { npsYesNoSwitches('form.resource-form, form.global-form'); });

// Field errors: a missing required field, or a reply the server ties to a
// field, is shown under that field instead of in a passing message.
function npsClearFieldErrors(form) {
    $(form).find('.nps-field-invalid').removeClass('nps-field-invalid');
    $(form).find('.nps-field-error').remove();
}

function npsMarkField(form, name, message, keep) {
    var el = $(form).find('[name="' + name + '"]').first();
    var group = el.closest('.form-group');
    if (!el.length || !group.length) return false;
    if (!keep) npsClearFieldErrors(form);
    group.addClass('nps-field-invalid');
    $('<span class="help-block nps-field-error" role="alert"></span>').text(message).appendTo(el.closest('div'));
    el.closest('details').prop('open', true);
    el.one('input change', function () { group.removeClass('nps-field-invalid').find('.nps-field-error').remove(); });
    return true;
}

// npsCheckRequired marks every shown required field left empty and brings
// the first into view; it reports whether the form may be sent.
function npsCheckRequired(form) {
    npsClearFieldErrors(form);
    var first = null, text = listText('info-required', 'Required');
    $(form).find('[required]').each(function () {
        var group = $(this).closest('.form-group');
        if (this.disabled || !group.is(':visible') || $.trim($(this).val() || '')) return;
        npsMarkField(form, this.name, text, true);
        if (!first) first = group;
    });
    if (!first) return true;
    first[0].scrollIntoView({block: 'center', behavior: 'smooth'});
    first.find('input, textarea, button.dropdown-toggle').first().trigger('focus');
    return false;
}

// npsErrorField names the field a server reply is about, if any.
function npsErrorField(msg) {
    msg = String(msg || '').toLowerCase();
    if (/client (can not be found|is not exist|id not found)/.test(msg)) return 'client_id';
    if (msg.indexOf('port cannot be opened') >= 0) return 'port';
    if (msg.indexOf('host has exist') >= 0) return 'host';
    if (msg.indexOf('vkey duplicate') >= 0) return 'vkey';
    if (msg.indexOf('registration key duplicate') >= 0) return 'register_key';
    if (msg.indexOf('web login username duplicate') >= 0) return 'web_username';
    return '';
}

// After a save the form gives way to the list it came from: back in history
// when that list is the page before, else the list of the entry's kind. The
// list reloads its rows when shown again from the history cache.
function npsLeave() {
    var target = '';
    try {
        var from = new URL(document.referrer);
        if (from.origin === location.origin && from.pathname !== location.pathname) target = document.referrer;
    } catch (e) { /* no referrer */ }
    if (target && history.length > 1) { history.back(); return; }
    location.replace(target || npsListURL());
}

function npsListURL() {
    var base = (window.nps && nps.web_base_url) || '', path = location.pathname.slice(base.length);
    if (path.indexOf('/client/') === 0) return base + '/client/list';
    if (/host/.test(path)) return base + '/index/hostlist';
    var list = {tcp: 'tcp', udp: 'udp', mixProxy: 'mix', secret: 'secret'}[$('#type').val()];
    return base + '/index/' + (list || 'tcp');
}

// npsFlash carries a message to the next page shown.
function npsFlash(msg, type) {
    try { sessionStorage.setItem('nps-flash', JSON.stringify({msg: msg, type: type})); } catch (e) { /* shown nowhere */ }
}
function npsShowFlash() {
    var f = null;
    try { f = JSON.parse(sessionStorage.getItem('nps-flash') || 'null'); sessionStorage.removeItem('nps-flash'); } catch (e) { return; }
    if (f && f.msg) showMsg(f.msg, f.type || 'success', 1500);
}
$(npsShowFlash);
window.addEventListener('pageshow', function (e) {
    if (!e.persisted) return;
    npsShowFlash();
    if (typeof window.npsRefresh === 'function') window.npsRefresh();
});
