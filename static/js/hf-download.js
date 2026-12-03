// Hugging Face search and download for an oMLX engine (the Engines page's
// Models tab). Expects #search-model-name, #search-btn, #pull-engine (the
// engine id) and the result/progress elements of that tab, plus
// buildPagination from pagination.js. A finished download calls
// window.onModelDownloaded(model) when the page defines it.

// setTone colours a status line: muted (the default), 'error' or 'ok'.
function setTone(el, tone) {
    el.classList.toggle('is-error', tone === 'error');
    el.classList.toggle('is-ok', tone === 'ok');
}

function startSearch() {
    const query = document.getElementById('search-model-name').value.trim();
    if (!query) return;

    const btn = document.getElementById('search-btn');
    const status = document.getElementById('search-status');
    const statusText = document.getElementById('search-status-text');
    const resultsContainer = document.getElementById('search-results-container');
    const resultsBody = document.getElementById('search-results-body');

    btn.disabled = true;
    btn.textContent = 'Searching…';
    status.classList.add('is-open');
    setTone(statusText);
    statusText.textContent = 'Searching Hugging Face…';
    resultsContainer.classList.add('is-hidden');
    resultsBody.innerHTML = '';

    const searchParams = new URLSearchParams({ q: query });
    const searchEngine = document.getElementById('pull-engine');
    if (searchEngine.value) searchParams.set('engine_id', searchEngine.value);
    fetch('/admin/omlx-search?' + searchParams)
        .then(response => response.json())
        .then(data => {
            btn.disabled = false;
            btn.textContent = 'Search';

            if (data.error) {
                statusText.textContent = 'Error: ' + data.error;
                setTone(statusText, 'error');
                return;
            }

            const results = data.results || [];
            if (results.length === 0) {
                statusText.textContent = 'No models found.';
                setTone(statusText);
                return;
            }

            statusText.textContent = 'Found ' + results.length + ' model(s).';
            setTone(statusText, 'ok');

            showSearchPage(results, 1);
            resultsContainer.classList.remove('is-hidden');
        })
        .catch(err => {
            btn.disabled = false;
            btn.textContent = 'Search';
            statusText.textContent = 'Connection error.';
            setTone(statusText, 'error');
        });
}

// Search results are shown SEARCH_PAGE_SIZE rows at a time. A page flip
// rebuilds the rows, so a download in progress is remembered by model name
// (searchDownloading) and its new button drawn busy, not as a second Download.
const SEARCH_PAGE_SIZE = 10;
const searchDownloading = new Set();

function showSearchPage(results, page) {
    const pages = Math.ceil(results.length / SEARCH_PAGE_SIZE);
    const resultsBody = document.getElementById('search-results-body');
    resultsBody.innerHTML = '';
    results.slice((page - 1) * SEARCH_PAGE_SIZE, page * SEARCH_PAGE_SIZE).forEach(model => {
        const row = document.createElement('tr');
        const nameCell = document.createElement('td');
        const sizeCell = document.createElement('td');
        const dlCell = document.createElement('td');
        const actionCell = document.createElement('td');
        const pullBtn = document.createElement('button');

        nameCell.textContent = model.Name;
        sizeCell.className = 'text-hint wraps';
        sizeCell.textContent = model.Size || '';
        dlCell.className = 'text-hint';
        dlCell.textContent = model.Downloads ? model.Downloads.toLocaleString() : '';

        pullBtn.className = 'btn btn-small';
        pullBtn.dataset.model = model.Name;
        const busy = searchDownloading.has(model.Name);
        pullBtn.disabled = busy;
        pullBtn.textContent = busy ? 'Downloading…' : 'Download';
        pullBtn.onclick = function() { startPullSearchResult(model.Name, pullBtn); };

        actionCell.appendChild(pullBtn);
        row.appendChild(nameCell);
        row.appendChild(sizeCell);
        row.appendChild(dlCell);
        row.appendChild(actionCell);
        resultsBody.appendChild(row);
    });
    buildPagination(document.getElementById('search-pagination'), page, pages,
        p => showSearchPage(results, p));
}

// btn is the row's own Download button, passed in by the click handler. Looking
// it up by id here would grab the Search button instead, disabling that and
// leaving it relabelled once the download finished.
function startPullSearchResult(modelName, btn) {
    watchDownload({ repo_id: modelName }, modelName, btn);
}

// resumeDownloads shows the downloads oMLX is already running: they outlive
// the page that started them, so a reloaded page asks oMLX and follows each
// one by its task id instead of starting it again.
function resumeDownloads() {
    const pullEngine = document.getElementById('pull-engine');
    if (!pullEngine || !pullEngine.value) return;
    fetch('/admin/engines/' + encodeURIComponent(pullEngine.value) + '/downloads')
        .then(r => r.ok ? r.json() : { downloads: [] })
        .then(data => (data.downloads || []).forEach(d => {
            if (searchDownloading.has(d.repo_id)) return;
            watchDownload({ task_id: d.task_id }, d.repo_id, null, d);
        }))
        .catch(() => {});
}

// watchDownload shows one download's progress. query starts it (repo_id) or
// follows one already running (task_id); btn, when given, is the row button
// to draw busy; first is the progress already known, drawn at once.
function watchDownload(query, modelName, btn, first) {
    const status     = document.getElementById('pull-status');
    const statusText = document.getElementById('pull-status-text');
    const fill       = document.getElementById('pull-progress-fill');
    const pct        = document.getElementById('pull-pct');
    const bytesEl    = document.getElementById('pull-bytes');

    searchDownloading.add(modelName);
    if (btn) { btn.disabled = true; btn.textContent = 'Downloading…'; }
    document.querySelectorAll('#search-results-body button[data-model]').forEach(b => {
        if (b.dataset.model === modelName) { b.disabled = true; b.textContent = 'Downloading…'; }
    });
    status.classList.add('is-open');
    setTone(statusText);
    statusText.textContent = first ? modelName + ': ' + first.status : 'Starting…';
    fill.style.width = '0%';
    pct.textContent = '';
    bytesEl.textContent = '';

    function fmt(b) {
        if (b >= 1e9) return (b / 1e9).toFixed(1) + ' GB';
        if (b >= 1e6) return Math.round(b / 1e6) + ' MB';
        return Math.round(b / 1e3) + ' KB';
    }

    function updateBar(completedB, totalB) {
        if (totalB > 0) {
            const p = Math.round((completedB / totalB) * 100);
            fill.style.width = p + '%';
            pct.textContent = p + '%';
            bytesEl.textContent = fmt(completedB) + ' / ' + fmt(totalB);
        }
    }

    function done(success) {
        // btn may have been replaced by a page flip; reset the one now shown.
        searchDownloading.delete(modelName);
        document.querySelectorAll('#search-results-body button[data-model]').forEach(b => {
            if (b.dataset.model === modelName) { b.disabled = false; b.textContent = 'Download'; }
        });
        if (btn) { btn.disabled = false; btn.textContent = 'Download'; }
        if (success) {
            statusText.textContent = modelName + ' downloaded.';
            if (window.onModelDownloaded) window.onModelDownloaded(modelName);
            setTone(statusText, 'ok');
            fill.style.width = '100%';
            pct.textContent = '100%';
            bytesEl.textContent = '';
        }
    }

    if (first) updateBar(first.completed || 0, first.total || 0);

    // The download is a GET (EventSource cannot POST), so the CSRF token rides
    // in the query string and the handler checks it there. The download runs
    // on the oMLX engine; closing the page stops only this progress view.
    const params = new URLSearchParams(Object.assign({}, query, {
        _csrf: document.querySelector('meta[name="csrf-token"]').content,
    }));
    const pullEngine = document.getElementById('pull-engine');
    if (pullEngine.value) params.set('engine_id', pullEngine.value);
    const es = new EventSource('/admin/omlx-download-stream?' + params);

    es.onmessage = (e) => {
        if (e.data === '[DONE]') { es.close(); return; }
        let d;
        try { d = JSON.parse(e.data); } catch (_) { return; }

        if (d.error) {
            statusText.textContent = 'Error: ' + d.error;
            setTone(statusText, 'error');
            es.close();
            done(false);
            return;
        }
        if (d.status) {
            setTone(statusText);
            statusText.textContent = modelName + ': ' + d.status;
        }
        if (d.total !== undefined) {
            updateBar(d.completed || 0, d.total || 0);
        }
        if (d.status === 'success') {
            es.close();
            done(true);
        }
    };

    es.onerror = () => {
        es.close();
        statusText.textContent = 'Connection error.';
        setTone(statusText, 'error');
        done(false);
    };
}

// The download runs on oMLX, not in this page: pick up any still running.
document.addEventListener('DOMContentLoaded', resumeDownloads);
