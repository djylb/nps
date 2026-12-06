/* Shared behaviour of the bootstrap-table lists (clients, tunnels, domains):
 * per-page column choice kept in localStorage, pinned view and option
 * columns, a header that stays in view while the page scrolls, and a
 * horizontal scroll bar fixed to the bottom of the visible page area. The page
 * scrolls inside div.wrapper-content (the window itself does not scroll) and
 * the table scrolls inside .fixed-table-body, both of which clip, so the
 * header and the bar are floating copies kept in step by script.
 * Below CARD_MAX_WIDTH the table is shown as cards, following the window
 * width; card view turns the floating parts and the pinned column off. */
(function (window, $) {
    'use strict';

    var STORAGE_PREFIX = 'nps.list.columns.';
    // the page sizes every list offers; 'all' shows every row
    var PAGE_LIST = [5, 10, 20, 50, 100, 'all'];
    // DEFAULT_PAGE_SIZE fits a usual setup on one page while keeping the rows
    // a page draws and live-refreshes small enough for a slow browser.
    var DEFAULT_PAGE_SIZE = 50;
    // what every list keeps across visits: the layout, never a search or a
    // page left over from another list or client
    var KEPT = ['bs.table.sortOrder', 'bs.table.sortName', 'bs.table.sortPriority', 'bs.table.pageList'];
    // windows narrower than this show the rows as cards
    var CARD_MAX_WIDTH = 768;

    function narrowScreen() {
        if (window.matchMedia) return window.matchMedia('(max-width: ' + (CARD_MAX_WIDTH - 1) + 'px)').matches;
        return window.innerWidth < CARD_MAX_WIDTH;
    }

    // followScreen switches the table between card view and table view when the
    // window crosses CARD_MAX_WIDTH, keeping the loaded page, the selection and
    // the expanded state that toggleView itself keeps.
    function followScreen(table) {
        var pending = false;
        function sync() {
            pending = false;
            if (!table.data('bootstrap.table')) return;
            if (!!table.bootstrapTable('getOptions').cardView === narrowScreen()) return;
            // toggleView draws the rows again, which closes the detail rows
            var open = table.find('> tbody > tr.detail-view').map(function () { return $(this).prev().attr('data-index'); }).get();
            table.bootstrapTable('toggleView');
            open.forEach(function (index) { table.bootstrapTable('expandRow', Number(index)); });
        }
        function schedule() {
            if (pending) return;
            pending = true;
            window.requestAnimationFrame(sync);
            window.setTimeout(function () { if (pending) sync(); }, 60);
        }
        $(window).on('resize orientationchange', schedule);
        if (window.matchMedia) {
            var query = window.matchMedia('(max-width: ' + (CARD_MAX_WIDTH - 1) + 'px)');
            if (query.addEventListener) query.addEventListener('change', schedule);
        }
    }

    function readSaved(key) {
        try {
            var saved = JSON.parse(window.localStorage.getItem(STORAGE_PREFIX + key));
            return saved && typeof saved === 'object' && !Array.isArray(saved) ? saved : null;
        } catch (e) {
            return null;
        }
    }

    function writeSaved(key, map) {
        try {
            window.localStorage.setItem(STORAGE_PREFIX + key, JSON.stringify(map));
        } catch (e) { /* storage unavailable: the defaults apply on the next visit */ }
    }

    function leafColumns(table) {
        var rows = table.bootstrapTable('getOptions').columns || [];
        return [].concat.apply([], rows).filter(function (c) { return c && c.field && !c.checkbox; });
    }

    function fieldValue(row, field) {
        return field.split('.').reduce(function (v, k) { return v == null ? undefined : v[k]; }, row);
    }

    function isOptionColumn(column) { return column.field === 'option'; }
    function isViewColumn(column) { return column.field === 'show'; }

    // init starts the table with the saved column choice applied to options.columns.
    // opts.key names the page; opts.columns need not carry the pinned option class.
    function init(table, options, opts) {
        table = $(table);
        var key = opts.key, saved = readSaved(key);
        options.columns.forEach(function (column) {
            if (!column.field || column.checkbox) return;
            if (isOptionColumn(column)) {
                column.switchable = false;
                column.class = ((column.class || '') + ' npslist-action').trim();
                return;
            }
            // pinned beside the option column; it stays switchable
            if (isViewColumn(column)) column.class = ((column.class || '') + ' npslist-view').trim();
            if (saved && typeof saved[column.field] === 'boolean' && column.switchable !== false) column.visible = saved[column.field];
        });
        table.on('column-switch.bs.table column-switch-all.bs.table', function () {
            var map = {};
            leafColumns(table).forEach(function (c) {
                if (c.switchable !== false) map[c.field] = !!c.visible;
            });
            writeSaved(key, map);
        });
        // one place for the page sizes and what is kept; cookieIdTable names
        // the storage keys and stays with the page, since users have it saved
        if (options.pagination !== false && options.pageList === undefined) options.pageList = PAGE_LIST;
        if (options.pageSize === undefined) options.pageSize = DEFAULT_PAGE_SIZE;
        if (options.cookie === undefined) options.cookie = true;
        if (!options.cookieIdTable) options.cookieIdTable = key;
        if (!options.cookieStorage) options.cookieStorage = 'localStorage';
        if (!options.cookiesEnabled) options.cookiesEnabled = KEPT;
        options.cardView = narrowScreen();
        // a header click goes ascending, descending, then back to the default order
        if (options.sortReset === undefined) options.sortReset = true;
        table.bootstrapTable(options);
        keepOpenDetails(table);
        // actions on the list reload its rows, keeping search, page, sort and open details
        window.npsRefresh = function () { npsRefreshTable(table); };
        if (opts.rowMenu) wireRowMenu(table, opts.rowMenu);
        new Enhancer(table);
        cardControls(table);
        followScreen(table);
        return table;
    }

    // detailColumns renders the given columns of a row for the detail view, with
    // the formatter of the column, so that a column hidden from the table is
    // still readable there. Fields without a column on this page are skipped,
    // and so are columns the page leaves out of the detail view: detail: false,
    // or a function(row, index) returning false for a row whose value is shown
    // elsewhere. The caller shows no heading when nothing is left.
    function detailColumns(table, row, index, fields) {
        table = $(table);
        var columns = leafColumns(table), html = '';
        fields.forEach(function (field) {
            var column = columns.filter(function (c) { return c.field === field; })[0];
            if (!column || column.detail === false) return;
            if (typeof column.detail === 'function' && !column.detail(row, index)) return;
            var value = fieldValue(row, field);
            var text = typeof column.formatter === 'function' ? column.formatter.call(column, value, row, index, field) : escapeHtml(value == null ? '' : value);
            // the detail view shows values as text: a badge of the table is
            // kept as its words, so every row of a section reads alike
            if (/\bbadge\b/.test(text)) {
                var box = $('<div>').html(text);
                box.find('.badge').removeClass(function (i, c) { return (c.match(/\bbadge(-\S+)?/g) || []).join(' '); });
                text = box.html();
            }
            html += '<div class="nps-kv" data-detail-column="' + escapeHtml(field) + '"><dt>' + column.title + '</dt><dd class="detail-column-value">' + text + '</dd></div>';
        });
        return html;
    }

    // cardControls gives card view what the table has in its header: an
    // expand button per card (bootstrap-table draws no detail icon there), a
    // select-all box and a sort choice, which has no header to click in card
    // view and calls the table's own sortBy. All are plain buttons and boxes,
    // reachable by touch and keyboard; CSS shows the bar only in card view.
    function cardControls(table) {
        var hasBoxes = (table.bootstrapTable('getOptions').columns || []).some(function (row) {
            return row.some(function (c) { return c && c.checkbox; });
        });
        var all = null;
        function sortBy(field, order) {
            table.bootstrapTable('sortBy', {field: field, sortOrder: order});
        }
        // sortReset() is the table's own way back to the default order; the
        // saved sort is dropped as a header click does, so a reload keeps it off
        function resetSort() {
            var options = table.bootstrapTable('getOptions');
            if (!options.sortName) return;
            table.bootstrapTable('sortReset');
            try {
                var storage = options.cookieStorage === 'sessionStorage' ? window.sessionStorage : window.localStorage;
                ['sortName', 'sortOrder'].forEach(function (name) {
                    storage.removeItem(options.cookieIdTable + '.bs.table.' + name);
                });
            } catch (e) { /* storage unavailable: nothing was saved */ }
        }
        function fillSort(bar) {
            var options = table.bootstrapTable('getOptions');
            var select = bar.find('.npslist-sort'), count = 0;
            select.empty().append($('<option value="" langtag="word-defaultsort">Default order</option>'));
            table.bootstrapTable('getVisibleColumns').forEach(function (c) {
                if (!c.sortable || !c.field) return;
                // the card's own title is the translated column title
                var title = $.trim(table.find('> tbody .card-view-field-' + c.field.replace(/\./g, '\\.') + ' .card-view-title').first().text());
                if (!title) return;
                select.append($('<option></option>').val(c.field).text(title));
                count++;
            });
            select.val(options.sortName || '');
            bar.find('.npslist-sort-dir i').attr('class', 'fa ' + (options.sortOrder === 'desc' ? 'fa-sort-amount-down' : 'fa-sort-amount-up'));
            bar.find('.npslist-sort-dir').prop('disabled', !options.sortName);
            bar.find('.npslist-card-sort').toggle(count > 0);
        }
        // bootstrap-table builds its container again on a locale change, so the
        // bar is checked after every body draw
        function ensureBar() {
            var host = table.closest('.bootstrap-table');
            all = null;
            if (!host.length) return;
            var bar = host.children('.npslist-card-bar');
            if (!bar.length) {
                bar = $('<div class="npslist-card-bar"></div>');
                if (hasBoxes) {
                    // the same box markup as the row boxes, so the theme styles it alike
                    var id = 'npslist-all-' + Math.random().toString(36).slice(2);
                    bar.append('<span class="npslist-card-all"><label><input type="checkbox" id="' + id + '"><span></span></label>' +
                        '<label for="' + id + '" langtag="word-selectall">Select all</label></span>');
                    bar.find('input').on('change', function () { table.bootstrapTable(this.checked ? 'checkAll' : 'uncheckAll'); });
                }
                bar.append('<span class="npslist-card-sort"><select class="form-control npslist-sort"></select>' +
                    '<button type="button" class="btn btn-default npslist-sort-dir"><i aria-hidden="true" class="fa fa-sort-amount-up"></i><span class="sr-only" langtag="word-sortdirection">Sort direction</span></button></span>');
                bar.find('.npslist-sort').on('change', function () {
                    var field = $(this).val(), options = table.bootstrapTable('getOptions');
                    if (!field) resetSort();
                    else if (field !== options.sortName) sortBy(field, 'asc');
                });
                bar.find('.npslist-sort-dir').on('click', function () {
                    var options = table.bootstrapTable('getOptions');
                    if (!options.sortName) return;
                    // ascending, descending, then the default order
                    if (options.sortOrder === 'asc') sortBy(options.sortName, 'desc');
                    else resetSort();
                });
                host.find('.fixed-table-container').first().before(bar);
            }
            fillSort(bar);
            if ($.fn.setLang && window.languages && window.languages.content) $('body').setLang('.npslist-card-bar');
            all = bar.find('.npslist-card-all input');
        }
        function syncAll() {
            if (!all || !all.length) return;
            var boxes = table.find('> tbody input[name=btSelectItem]:not(:disabled)');
            all.prop('checked', boxes.length > 0 && boxes.filter(':checked').length === boxes.length);
        }
        function expandState(index, open) {
            var button = table.find('> tbody > tr[data-index="' + index + '"] .npslist-expand');
            button.attr('aria-expanded', String(open));
            button.find('i').toggleClass('fa-chevron-down', !open).toggleClass('fa-chevron-up', open);
        }
        table.on('post-body.bs.table', function () {
            var options = table.bootstrapTable('getOptions');
            ensureBar();
            syncAll();
            if (!options.cardView || !options.detailView) return;
            table.find('> tbody > tr[data-index]').each(function () {
                var tr = $(this), cards = tr.find('.card-views').first();
                if (!cards.length || cards.find('.npslist-expand').length) return;
                var open = tr.next().is('tr.detail-view');
                // the click stays on the button: the table's cell handler would look up a column for it
                var button = $('<button type="button" class="btn btn-default npslist-expand"></button>').attr('aria-expanded', String(open))
                    .append('<i class="fa ' + (open ? 'fa-chevron-up' : 'fa-chevron-down') + '" aria-hidden="true"></i> ')
                    .append('<span langtag="word-details">Details</span>')
                    .on('click', function (e) {
                        e.stopPropagation();
                        table.bootstrapTable('toggleDetailView', Number(tr.attr('data-index')));
                    });
                cards.append($('<div class="card-view npslist-card-more"></div>').append(button));
            });
            if ($.fn.setLang && window.languages && window.languages.content) $('body').setLang('.npslist-expand');
        });
        table.on('check.bs.table uncheck.bs.table check-all.bs.table uncheck-all.bs.table', syncAll);
        table.on('expand-row.bs.table', function (e, index) {
            expandState(index, true);
            // a card is one cell spanning the columns; the detail cell must span as many
            if (!table.bootstrapTable('getOptions').cardView) return;
            var tr = table.find('> tbody > tr[data-index="' + index + '"]');
            tr.next('tr.detail-view').children('td').attr('colspan', tr.children('td').first().attr('colspan') || 1);
        });
        table.on('collapse-row.bs.table', function (e, index) { expandState(index, false); });
    }

    // pageScroller returns the element the page scrolls in: the nearest
    // ancestor that scrolls vertically (div.wrapper-content in the layout), or
    // null when only the window scrolls.
    function pageScroller(node) {
        var el = node.closest('.wrapper-content');
        if (el) return el;
        for (el = node.parentElement; el && el !== document.body && el !== document.documentElement; el = el.parentElement) {
            var oy = getComputedStyle(el).overflowY;
            if ((oy === 'auto' || oy === 'scroll') && el.scrollHeight > el.clientHeight) return el;
        }
        return null;
    }

    function Enhancer(table) {
        var self = this;
        self.table = table;
        table.data('npsListEnhancer', self);
        self.host = table.closest('.bootstrap-table');
        // the class goes on an element bootstrap-table leaves alone
        self.page = table.closest('.ibox-content, .content');
        if (!self.page.length) self.page = self.host.parent();
        self.scroller = table.closest('.fixed-table-body');
        // the element the page scrolls in; null when the window scrolls
        self.root = pageScroller(table[0]);
        self.head = null;
        self.bar = null;
        self.pending = 0;
        self.page.addClass('npslist');
        self.build();
        table.on('post-body.bs.table reset-view.bs.table column-switch.bs.table column-switch-all.bs.table sort.bs.table ' +
            'check.bs.table uncheck.bs.table check-all.bs.table uncheck-all.bs.table expand-row.bs.table collapse-row.bs.table ' +
            'load-success.bs.table toggle.bs.table', function () { self.schedule(true); });
        self.bar.on('scroll', function () { self.syncFromBar(); });
        // scroll does not bubble; capture catches the page scroller, the window
        // and the table body, which bootstrap-table may replace
        document.addEventListener('scroll', function (e) {
            if (e.target === self.table.closest('.fixed-table-body')[0]) self.scroller = $(e.target), self.syncFromScroller();
            self.schedule(false);
        }, true);
        $(window).on('resize orientationchange', function () { self.schedule(true); });
        if (window.ResizeObserver) {
            var observer = new ResizeObserver(function () { self.schedule(true); });
            observer.observe(table[0]);
            observer.observe(self.page[0]);
            if (self.root) observer.observe(self.root);
        }
        if (window.MutationObserver) {
            // sorting marks, translations and column switches change the header
            new MutationObserver(function () { self.schedule(true); })
                .observe(table.find('thead')[0] || table[0], {subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ['class']});
        }
        self.schedule(true);
    }

    Enhancer.prototype.build = function () {
        var self = this;
        self.head = $('<div class="npslist-head" aria-hidden="true" inert></div>').hide().appendTo(document.body);
        self.bar = $('<div class="npslist-hbar" aria-hidden="true"><div class="npslist-hbar-fill"></div></div>').hide().appendTo(document.body);
        // a click on the floating header acts on the real header cell at the same position
        self.head.on('click', 'th', function (e) {
            var index = $(this).index();
            var real = self.table.find('> thead > tr').last().children('th').eq(index);
            if (!real.length) return;
            // bootstrap-table listens on the cell content, not on the cell
            var box = real.find('input[type=checkbox]').first(), inner = real.find('.th-inner').first();
            if (box.length) {
                box[0].click();
            } else if (inner.length) {
                inner[0].click();
            }
        });
    };

    Enhancer.prototype.schedule = function (rebuild) {
        var self = this;
        if (rebuild) self.dirty = true;
        if (self.pending) return;
        // a timer backs the frame up: hidden tabs do not run animation frames
        function run() {
            if (!self.pending) return;
            self.pending = 0;
            self.update();
        }
        self.pending = 1;
        window.requestAnimationFrame(run);
        window.setTimeout(run, 60);
    };

    Enhancer.prototype.cardView = function () {
        var options = this.table.bootstrapTable('getOptions');
        return !!options.cardView || this.page.find('.card-views').length > 0;
    };

    Enhancer.prototype.topOffset = function () {
        var nav = document.querySelector('.navbar-fixed-top');
        if (nav && getComputedStyle(nav).position === 'fixed') return Math.max(0, nav.getBoundingClientRect().bottom);
        return 0;
    };

    // area returns the part of the screen the page is seen in: the scroll
    // container (the footer lies below it, outside).
    Enhancer.prototype.area = function () {
        var box = this.root ? this.root.getBoundingClientRect() : {left: 0, top: 0, right: window.innerWidth, bottom: window.innerHeight};
        var area = {
            left: box.left,
            top: Math.max(box.top, 0),
            // the vertical scroll bar of the container is not part of it
            right: this.root ? box.left + this.root.clientWidth : box.right,
            bottom: Math.min(box.bottom, window.innerHeight)
        };
        return area;
    };

    // pinned measures the option column, which the view column sits beside,
    // and hands the offset to the style sheet.
    Enhancer.prototype.pinned = function () {
        var th = this.table.find('> thead > tr').last().children('th.npslist-action')[0];
        var width = th && th.offsetWidth > 0 ? th.getBoundingClientRect().width : 0;
        var value = Math.max(0, Math.floor(width)) + 'px';
        if (this.offset === value) return;
        this.offset = value;
        this.page[0].style.setProperty('--npslist-action-w', value);
        this.head[0].style.setProperty('--npslist-action-w', value);
    };

    Enhancer.prototype.showBar = function (on, height) {
        if (!on) this.bar.hide();
        if (this.barOn === on) return;
        this.barOn = on;
        // lets other floating controls (back to top) make room
        window.dispatchEvent(new CustomEvent('npslist:hbar', {detail: {visible: on, height: height || 0}}));
    };

    Enhancer.prototype.update = function () {
        var self = this;
        self.scroller = self.table.closest('.fixed-table-body');
        self.root = pageScroller(self.table[0]);
        var off = !self.table.is(':visible') || self.cardView();
        self.page.toggleClass('npslist-card', self.cardView());
        if (off) {
            self.head.hide();
            self.showBar(false);
            self.dirty = false;
            return;
        }
        self.pinned();
        var el = self.scroller[0];
        var area = self.area();
        var rect = el.getBoundingClientRect();
        var overflowing = el.scrollWidth > el.clientWidth + 1;

        // floating header
        var thead = self.table.find('> thead')[0];
        var show = false;
        if (thead) {
            var headRect = thead.getBoundingClientRect(), top = Math.max(self.topOffset(), area.top);
            var tableRect = self.table[0].getBoundingClientRect();
            show = headRect.top < top && tableRect.bottom - headRect.height > top && rect.top < area.bottom;
            if (show) {
                if (self.dirty || !self.head.children().length) self.rebuildHead(thead);
                var left = Math.max(rect.left, area.left), right = Math.min(rect.left + el.clientWidth, area.right);
                self.head.css({top: top + 'px', left: left + 'px', width: Math.max(0, right - left) + 'px'}).show();
                self.headShift = left - rect.left;
                self.head[0].scrollLeft = el.scrollLeft + self.headShift;
            }
        }
        if (!show) self.head.hide();

        // fixed horizontal scroll bar at the lower edge of the visible area,
        // only while the table's own bar (at the foot of the table) is below it
        var barShow = overflowing && rect.bottom > area.bottom + 1 && rect.top < area.bottom - 40;
        if (barShow) {
            var l = Math.max(rect.left, area.left), r = Math.min(rect.left + el.clientWidth, area.right);
            self.bar.css({left: l + 'px', width: Math.max(0, r - l) + 'px', bottom: (window.innerHeight - area.bottom) + 'px'}).show();
            self.bar.children().css('width', el.scrollWidth + 'px');
            if (self.bar[0].scrollLeft !== el.scrollLeft) self.bar[0].scrollLeft = el.scrollLeft;
            self.showBar(true, self.bar[0].offsetHeight);
        } else {
            self.showBar(false);
        }
        self.dirty = false;
    };

    Enhancer.prototype.rebuildHead = function (thead) {
        var table = this.table, clone = $('<table></table>').attr('class', table.attr('class')).addClass('npslist-head-table');
        var copy = $(thead).clone(false, false);
        copy.find('[id]').removeAttr('id');
        copy.find('[tabindex]').removeAttr('tabindex');
        var realCells = $(thead).find('> tr').last().children('th');
        copy.children('tr').last().children('th').each(function (i) {
            var real = realCells.eq(i);
            if (real.length) $(this).css({width: real[0].getBoundingClientRect().width + 'px', minWidth: real[0].getBoundingClientRect().width + 'px'});
            var box = $(this).find('input[type=checkbox]')[0], realBox = real.find('input[type=checkbox]')[0];
            if (box && realBox) box.checked = realBox.checked;
        });
        clone.append(copy).css({width: table[0].getBoundingClientRect().width + 'px', tableLayout: 'fixed'});
        this.head.empty().append(clone);
    };

    Enhancer.prototype.syncFromScroller = function () {
        var el = this.scroller[0];
        if (this.bar.is(':visible') && this.bar[0].scrollLeft !== el.scrollLeft) this.bar[0].scrollLeft = el.scrollLeft;
        if (this.head.is(':visible')) this.head[0].scrollLeft = el.scrollLeft + (this.headShift || 0);
    };

    Enhancer.prototype.syncFromBar = function () {
        var el = this.scroller[0];
        if (el.scrollLeft !== this.bar[0].scrollLeft) el.scrollLeft = this.bar[0].scrollLeft;
    };

    /* ---------- shared row controls: switch, ⋯ menu, pager ---------- */

    function attrs(map) {
        return Object.keys(map || {}).map(function (k) { return ' ' + k + '="' + escapeHtml(String(map[k])) + '"'; }).join('');
    }

    // switchHtml is the on/off control of a row: a button with role switch
    // whose data attributes the page's click handler reads.
    // npsRefreshTable reloads the rows of the current page; keepOpenDetails
    // opens the details again.
    function npsRefreshTable(table) {
        table.bootstrapTable('refresh', {silent: true});
    }

    // keepOpenDetails makes every reload of table (the refresh button, an
    // action's in-place refresh) open again, with the new rows, the details
    // that were open, found by entry id since a sort by a changing value may
    // move them.
    function keepOpenDetails(table) {
        var open = null;
        table.on('refresh.bs.table', function () {
            var data = table.bootstrapTable('getData');
            open = {};
            table.find('> tbody > tr.detail-view').each(function () {
                var row = data[Number($(this).prev().attr('data-index'))];
                if (row) open[row.Id] = true;
            });
        });
        table.on('load-success.bs.table', function () {
            if (!open) return;
            var ids = open;
            open = null;
            table.bootstrapTable('getData').forEach(function (row, index) {
                if (!ids[row.Id]) return;
                // the table may keep a detail open itself, with the old content
                table.bootstrapTable('collapseRow', index);
                table.bootstrapTable('expandRow', index);
            });
        });
    }

    function switchHtml(on, data) {
        var word = on ? 'word-enabled' : 'word-paused';
        return '<button type="button" class="nps-switch" role="switch" aria-checked="' + !!on + '"' + attrs(data)
            + ' langtitle="' + word + '"><span class="sr-only" langtag="' + word + '"></span></button>';
    }

    // statusSwitch is a switch that starts or stops through submitform: it
    // posts startArgs to start, or stopArgs (default startArgs) to stop.
    function statusSwitch(on, start, stop, startArgs, stopArgs) {
        return switchHtml(on, {'data-start': start, 'data-stop': stop,
            'data-start-args': JSON.stringify(startArgs), 'data-stop-args': JSON.stringify(stopArgs || startArgs)});
    }
    $(document).on('click', '.nps-switch[data-start]', function () {
        var on = this.getAttribute('aria-checked') === 'true';
        // shown at once; a failure reloads the rows and puts it back
        this.setAttribute('aria-checked', String(!on));
        submitform(on ? 'stop' : 'start', this.getAttribute(on ? 'data-stop' : 'data-start'),
            JSON.parse(this.getAttribute(on ? 'data-stop-args' : 'data-start-args')), this);
    });

    // The ⋯ menu: one open at a time, placed on the body so that no
    // scrolling table clips it, driven by mouse, touch and keyboard.
    // menu.open(button, items, onPick) takes items of the form
    // {icon, label (language key), href | act, danger, blank} or '-' for a rule;
    // onPick(act) runs after the menu closed.
    var menu = null;
    function closeMenu(refocus) {
        if (!menu) return;
        var m = menu;
        menu = null;
        m.el.remove();
        m.button.setAttribute('aria-expanded', 'false');
        if (refocus && document.contains(m.button)) m.button.focus({preventScroll: true});
    }
    function openMenu(button, items, onPick) {
        var again = menu && menu.button === button;
        closeMenu(again);
        if (again) return;
        var html = items.filter(Boolean).map(function (it) {
            if (it === '-') return '<hr>';
            var inner = '<i class="fa ' + it.icon + ' fa-fw" aria-hidden="true"></i><span langtag="' + it.label + '"></span>';
            var cls = it.danger ? ' class="nps-danger"' : '';
            if (it.href) return '<a role="menuitem"' + cls + ' href="' + escapeHtml(it.href) + '"' + (it.blank ? ' target="_blank" rel="noopener"' : '') + '>' + inner + '</a>';
            return '<button role="menuitem" type="button"' + cls + ' data-act="' + escapeHtml(it.act) + '">' + inner + '</button>';
        }).join('').replace(/^(<hr>)+|(<hr>)+$/g, '').replace(/(<hr>)+/g, '<hr>');
        var el = $('<div class="nps-menu" role="menu"></div>').html(html);
        $('body').append(el);
        if ($.fn.setLang && window.languages && window.languages.content) $('body').setLang('.nps-menu');
        var b = button.getBoundingClientRect(), w = el.outerWidth(), h = el.outerHeight();
        var top = b.bottom + 4, left = Math.max(8, Math.min(b.right - w, window.innerWidth - w - 8));
        if (top + h > window.innerHeight - 8 && b.top - h - 4 > 8) top = b.top - h - 4;
        el.css({top: top + window.scrollY, left: left + window.scrollX});
        button.setAttribute('aria-expanded', 'true');
        menu = {el: el, button: button, pick: onPick};
        el.find('[role="menuitem"]').first().focus();
    }
    $(document).on('click', '.nps-menu [data-act]', function () {
        var m = menu, act = this.getAttribute('data-act');
        closeMenu(true);
        if (m && m.pick) m.pick(act);
    });
    $(document).on('click', '.nps-menu a[role="menuitem"]', function () { closeMenu(false); });
    $(document).on('keydown', '.nps-menu', function (e) {
        var items = $(this).find('[role="menuitem"]').get(), i = items.indexOf(document.activeElement);
        if (e.key === 'Escape') { e.preventDefault(); closeMenu(true); }
        else if (e.key === 'ArrowDown') { e.preventDefault(); items[(i + 1) % items.length].focus(); }
        else if (e.key === 'ArrowUp') { e.preventDefault(); items[(i - 1 + items.length) % items.length].focus(); }
        else if (e.key === 'Home') { e.preventDefault(); items[0].focus(); }
        else if (e.key === 'End') { e.preventDefault(); items[items.length - 1].focus(); }
        else if (e.key === 'Tab') closeMenu(false);
    });
    $(document).on('click', function (e) {
        if (menu && !$(e.target).closest('.nps-menu').length && e.target !== menu.button && !$.contains(menu.button, e.target)) closeMenu(false);
    });
    $(window).on('resize', function () { closeMenu(false); });

    // rowActions is the option cell of a table row: the links of links
    // ({icon, label, href}, for actions used often enough to stay in view),
    // an edit button (when the row has one) and the ⋯ button whose items the
    // page's rowMenu option gives; init wires the ⋯ button.
    function rowActions(row, editHref, links) {
        var id = escapeHtml(String(row.Id != null ? row.Id : ''));
        return '<div class="nps-row-actions">'
            + (links || []).map(function (l) {
                return '<a class="nps-icon-btn" href="' + escapeHtml(l.href) + '" langtitle="' + escapeHtml(l.label) + '"><i class="fa ' + escapeHtml(l.icon) + '" aria-hidden="true"></i><span class="sr-only" langtag="' + escapeHtml(l.label) + '"></span></a>';
            }).join('')
            + (editHref ? '<a class="nps-icon-btn" href="' + escapeHtml(editHref) + '" langtitle="word-edit"><i class="fa fa-edit" aria-hidden="true"></i><span class="sr-only" langtag="word-edit"></span></a>' : '')
            + '<button type="button" class="nps-icon-btn nps-more" aria-haspopup="menu" aria-expanded="false" data-row="' + id + '" langtitle="word-more"><i class="fa fa-ellipsis-h" aria-hidden="true"></i><span class="sr-only" langtag="word-more"></span></button>'
            + '</div>';
    }
    function wireRowMenu(table, rowMenu) {
        table.on('click', '.nps-more', function (e) {
            e.stopPropagation();
            var row = table.bootstrapTable('getRowByUniqueId', this.getAttribute('data-row'));
            if (!row) return;
            var spec = rowMenu(row);
            openMenu(this, spec.items, spec.pick);
        });
    }

    // savedPageSize reads the page size a list keeps under the key
    // bootstrap-table's cookie extension uses, so a card list and a table
    // list share one setting format: a number or 'all'.
    function savedPageSize(id, fallback) {
        try {
            var v = window.localStorage.getItem(id + '.bs.table.pageList');
            if (v === 'all') return 'all';
            if (PAGE_LIST.indexOf(Number(v)) >= 0) return Number(v);
        } catch (e) { /* storage unavailable */ }
        return fallback;
    }
    function savePageSize(id, size) {
        try { window.localStorage.setItem(id + '.bs.table.pageList', String(size)); } catch (e) { /* the default applies next time */ }
    }

    // pager gives a list drawn by the page itself (the domain cards) the
    // pagination bar of the tables: the same page sizes, words and markup.
    // pager(id, el, onChange) returns {size(), slice(list, page), draw(page, total)};
    // onChange(page) is called when the user picks a page or a size.
    function pager(id, el, onChange) {
        var size = savedPageSize(id, DEFAULT_PAGE_SIZE);
        el = $(el);
        function locale() {
            var all = $.fn.bootstrapTable.locales, cur = window.languages && languages.current;
            return all[cur] || all['en-US'] || $.fn.bootstrapTable.defaults;
        }
        function perPage() { return size === 'all' ? Infinity : size; }
        function pages(total) { return size === 'all' ? 1 : Math.max(1, Math.ceil(total / size)); }
        var last = null;
        function draw(page, total) {
            last = [page, total];
            var L = locale(), n = pages(total);
            if (!total) { el.attr('hidden', true).empty(); return; }
            var from = size === 'all' ? 1 : (page - 1) * size + 1, to = Math.min(total, page * perPage());
            var sizes = PAGE_LIST.map(function (s) {
                var text = s === 'all' ? L.formatAllRows() : s;
                return '<a class="dropdown-item' + (s === size ? ' active' : '') + '" href="#" data-size="' + s + '">' + text + '</a>';
            }).join('');
            var shown = '<span class="page-size">' + (size === 'all' ? L.formatAllRows() : size) + '</span>';
            var info = '<div class="float-left pagination-detail"><span class="pagination-info">' + L.formatShowingRows(from, to, total) + '</span>'
                + '<div class="page-list">' + L.formatRecordsPerPage('<div class="btn-group dropdown dropup"><button class="btn btn-secondary dropdown-toggle" type="button" data-toggle="dropdown" aria-haspopup="true" aria-expanded="false">'
                + shown + ' <span class="caret"></span></button><div class="dropdown-menu">' + sizes + '</div></div>') + '</div></div>';
            var nav = '';
            if (n > 1) {
                var items = [], lo = Math.max(1, page - 2), hi = Math.min(n, page + 2);
                function item(p, label, cls, aria) {
                    return '<li class="page-item' + (cls ? ' ' + cls : '') + '"><a class="page-link" href="#" data-page="' + p + '"' + (aria ? ' aria-label="' + aria + '"' : '') + '>' + label + '</a></li>';
                }
                items.push(item(Math.max(1, page - 1), '‹', page <= 1 ? 'disabled' : '', L.formatSRPaginationPreText && L.formatSRPaginationPreText()));
                if (lo > 1) items.push(item(1, 1, ''), lo > 2 ? '<li class="page-item disabled"><span class="page-link">…</span></li>' : '');
                for (var p = lo; p <= hi; p++) items.push(item(p, p, p === page ? 'active' : ''));
                if (hi < n) items.push(hi < n - 1 ? '<li class="page-item disabled"><span class="page-link">…</span></li>' : '', item(n, n, ''));
                items.push(item(Math.min(n, page + 1), '›', page >= n ? 'disabled' : '', L.formatSRPaginationNextText && L.formatSRPaginationNextText()));
                nav = '<div class="float-right pagination"><ul class="pagination">' + items.join('') + '</ul></div>';
            }
            // inside .bootstrap-table so that the tables' own pagination styles apply
            el.removeAttr('hidden').html('<div class="bootstrap-table"><div class="fixed-table-pagination">' + info + nav + '</div></div>');
        }
        el.on('click', '[data-size]', function (e) {
            e.preventDefault();
            var v = this.getAttribute('data-size');
            size = v === 'all' ? 'all' : Number(v);
            savePageSize(id, size);
            onChange(1);
        });
        el.on('click', '[data-page]', function (e) {
            e.preventDefault();
            if ($(this).parent().hasClass('disabled') || $(this).parent().hasClass('active')) return;
            onChange(Number(this.getAttribute('data-page')) || 1);
        });
        return {
            pages: pages,
            slice: function (list, page) { return size === 'all' ? list : list.slice((page - 1) * size, page * size); },
            pageOf: function (index) { return size === 'all' ? 1 : Math.floor(index / size) + 1; },
            draw: draw,
            // redraw draws the bar again in the current language
            redraw: function () { if (last) draw(last[0], last[1]); }
        };
    }

    window.npsList = {
        init: init, refresh: npsRefreshTable, detailColumns: detailColumns, PAGE_LIST: PAGE_LIST,
        switchHtml: switchHtml, statusSwitch: statusSwitch, rowActions: rowActions, pager: pager,
        menu: {open: openMenu, close: closeMenu}
    };
})(window, jQuery);
