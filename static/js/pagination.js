// buildPagination fills paginationEl with Prev / page-number / Next buttons
// (.page-btn, styled under .pagination) for a 1-based page out of pages, and
// calls onPageChange(n) when one is clicked. One page or none clears it.
// Shared by the logs page and the settings page's model search.
function buildPagination(paginationEl, page, pages, onPageChange) {
    if (pages <= 1) { paginationEl.innerHTML = ''; return; }

    const btn = (label, p, active, disabled) =>
        `<button type="button" class="page-btn${active ? ' is-current' : ''}" data-page="${p}"${disabled ? ' disabled' : ''}>${label}</button>`;
    const gap = '<span class="page-gap">…</span>';

    const lo = Math.max(1, page - 2), hi = Math.min(pages, page + 2);
    let html = btn('&#8592; Prev', page - 1, false, page <= 1);
    if (lo > 1)        html += btn('1', 1, false, false);
    if (lo > 2)        html += gap;
    for (let p = lo; p <= hi; p++) html += btn(p, p, p === page, false);
    if (hi < pages-1)  html += gap;
    if (hi < pages)    html += btn(pages, pages, false, false);
    html += btn('Next &#8594;', page + 1, false, page >= pages);

    paginationEl.innerHTML = html;
    paginationEl.querySelectorAll('button[data-page]').forEach(b => {
        if (!b.disabled) b.addEventListener('click', () => onPageChange(+b.dataset.page));
    });
}
