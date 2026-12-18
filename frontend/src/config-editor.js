export function highlightEnvText(highlight, text) {
    const doc = highlight.ownerDocument;
    highlight.replaceChildren();
    for (const line of text.split('\n')) {
        const span = doc.createElement('span');
        if (/^\s*#/.test(line)) { span.className = 'env-comment'; span.textContent = line; }
        else {
            const assignment = /^(\s*(?:export\s+)?[\w.]+\s*=\s*)(.*)$/.exec(line);
            if (assignment) {
                const key = doc.createElement('span'); key.className = 'env-key'; key.textContent = assignment[1];
                const value = doc.createElement('span'); value.className = 'env-value'; value.textContent = assignment[2];
                span.append(key, value);
            } else span.textContent = line;
        }
        highlight.append(span, doc.createTextNode('\n'));
    }
}

export function createConfigEditor({input, status, path, highlight, saveBtn, api, onStateChange}) {
    let loaded = false;
    let saved = '';
    let revision = '';
    let running;
    function report(state, message) {
        if (status) status.textContent = message;
        if (typeof onStateChange === 'function') onStateChange({state, message});
    }
    function refreshHighlight() {
        if (!highlight) return;
        highlightEnvText(highlight, input.value);
        highlight.scrollTop = input.scrollTop;
        highlight.scrollLeft = input.scrollLeft;
    }
    async function load() {
        if (loaded) return;
        input.disabled = true;
        if (saveBtn) saveBtn.disabled = true;
        report('loading', 'Завантаження…');
        try {
            const doc = await api.GetEnvConfig();
            input.value = doc.content;
            refreshHighlight();
            saved = doc.content;
            revision = doc.revision;
            path.textContent = doc.path;
            loaded = true;
            report('saved', 'Збережено');
            input.disabled = false;
            if (saveBtn) saveBtn.disabled = false;
        } catch (error) { report('error', String(error)); }
    }
    async function flush() {
        if (running) { await running; return flush(); }
        if (!loaded || input.value === saved) return true;
        const snapshot = input.value;
        if (saveBtn) saveBtn.disabled = true;
        report('saving', 'Зберігається…');
        running = (async () => {
            try {
                revision = await api.SaveEnvConfig(snapshot, revision);
                saved = snapshot;
                if (input.value === saved) {
                    report('saved', 'Збережено');
                } else {
                    report('dirty', 'Є незбережені зміни');
                }
                return true;
            } catch (error) { report('error', String(error)); return false; }
        })();
        const result = await running;
        running = null;
        if (saveBtn && loaded) saveBtn.disabled = false;
        return result;
    }
    if (saveBtn) {
        saveBtn.addEventListener('click', () => { flush(); });
    }
    input.addEventListener('input', () => {
        refreshHighlight();
        if (loaded && input.value === saved) {
            report('saved', 'Збережено');
            return;
        }
        report('dirty', 'Є незбережені зміни');
    });
    if (highlight) input.addEventListener('scroll', () => { highlight.scrollTop = input.scrollTop; highlight.scrollLeft = input.scrollLeft; });
    return {load, flush, save: flush};
}
