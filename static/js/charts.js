// Readout for the server-drawn line charts (internal/web/svgchart.go): a
// hairline that snaps to the nearest recorded time, and every line's value
// there. With the keyboard: focus a chart, then the arrow keys. Listens on
// the document, so charts that are swapped in later work too.
(function () {
    let area = null, box = null, hair = null;

    function points(el) {
        return Array.from(el.querySelectorAll('.chart-line'), function (line) {
            return {
                name: line.dataset.name,
                ref: line.classList.contains('is-ref'),
                at: line.dataset.pts.split(' ').map(function (p) { const i = p.indexOf(':'); return [+p.slice(0, i), +p.slice(i + 1)]; }),
            };
        });
    }

    function clear() {
        if (box) box.remove();
        if (hair) hair.remove();
        area = box = hair = null;
    }

    // Show the recorded time nearest to sec (seconds after the chart's start).
    function show(el, sec) {
        const lines = points(el);
        let t = null;
        lines.forEach(function (l) {
            l.at.forEach(function (p) { if (t === null || Math.abs(p[0] - sec) < Math.abs(t - sec)) t = p[0]; });
        });
        if (t === null) return;
        if (area !== el) {
            clear();
            area = el;
            hair = document.createElement('div');
            hair.className = 'chart-hair';
            box = document.createElement('div');
            box.className = 'chart-tip';
            box.setAttribute('role', 'status');
            el.append(hair, box);
        }
        const x = t / +el.dataset.span * 100;
        hair.style.left = x + '%';
        box.style.left = x + '%';
        box.classList.toggle('is-left', x > 60);
        const when = document.createElement('span');
        when.className = 'chart-tip-when';
        when.textContent = new Date((+el.dataset.from + t + +el.dataset.clock) * 1000)
            .toLocaleString('en-GB', { timeZone: 'UTC', weekday: 'short', hour: '2-digit', minute: '2-digit' });
        box.replaceChildren(when);
        lines.forEach(function (l) {
            const p = l.at.find(function (q) { return q[0] === t; });
            if (!p) return;
            const row = document.createElement('span');
            row.className = 'chart-tip-row' + (l.ref ? ' is-ref' : '');
            const v = document.createElement('strong');
            v.textContent = (Math.round(p[1] * 10) / 10) + el.dataset.unit;
            row.append(v);
            if (lines.length > 1) row.append(' ' + l.name);
            box.append(row);
        });
        el.dataset.at = t;
    }

    document.addEventListener('pointermove', function (e) {
        const el = e.target.closest && e.target.closest('.chart-area');
        if (!el) { if (area && !area.contains(document.activeElement)) clear(); return; }
        const r = el.getBoundingClientRect();
        show(el, (e.clientX - r.left) / r.width * +el.dataset.span);
    });
    document.addEventListener('focusin', function (e) {
        const el = e.target.closest('.chart-area');
        if (el && area !== el) show(el, +el.dataset.span);
    });
    document.addEventListener('focusout', function (e) {
        if (e.target.closest('.chart-area')) clear();
    });
    document.addEventListener('keydown', function (e) {
        const el = e.target.closest && e.target.closest('.chart-area');
        if (!el) return;
        if (e.key === 'Escape') { clear(); return; }
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
        e.preventDefault();
        const times = points(el).flatMap(function (l) { return l.at.map(function (p) { return p[0]; }); });
        const sorted = Array.from(new Set(times)).sort(function (a, b) { return a - b; });
        const i = sorted.indexOf(+el.dataset.at);
        show(el, sorted[Math.min(Math.max(i + (e.key === 'ArrowLeft' ? -1 : 1), 0), sorted.length - 1)]);
    });
})();
