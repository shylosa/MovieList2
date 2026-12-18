export const SETTINGS_SAVED_NOTICE = 'Налаштування збережено та застосовано.';
export const SETTINGS_RESTART_NOTICE = 'Налаштування збережено. Щоб застосувати новий шлях БД або постерів, перезапустіть програму.';

export function highlightJsonText(highlight, text) {
    const doc = highlight.ownerDocument;
    highlight.replaceChildren();
    const len = text.length;
    let i = 0;

    function appendSpan(className, value) {
        const span = doc.createElement('span');
        span.className = className;
        span.textContent = value;
        highlight.append(span);
    }

    while (i < len) {
        const ch = text[i];

        if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r') {
            let j = i + 1;
            while (j < len && (text[j] === ' ' || text[j] === '\t' || text[j] === '\n' || text[j] === '\r')) j++;
            highlight.append(doc.createTextNode(text.slice(i, j)));
            i = j;
            continue;
        }

        if (ch === '"') {
            let j = i + 1;
            while (j < len) {
                if (text[j] === '\\') {
                    j += 2;
                    continue;
                }
                if (text[j] === '"') {
                    j++;
                    break;
                }
                if (text[j] === '\n' || text[j] === '\r') {
                    break;
                }
                j++;
            }
            let k = j;
            while (k < len && (text[k] === ' ' || text[k] === '\t' || text[k] === '\n' || text[k] === '\r')) k++;
            const isKey = text[j - 1] === '"' && j > i + 1 && text[k] === ':';
            appendSpan(isKey ? 'json-key' : 'json-string', text.slice(i, j));
            i = j;
            continue;
        }

        if (ch === '{' || ch === '}' || ch === '[' || ch === ']' || ch === ':' || ch === ',') {
            appendSpan('json-punct', ch);
            i++;
            continue;
        }

        const rest = text.slice(i);
        const numMatch = /^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?(?=$|[\s,\]}:])/.exec(rest);
        if (numMatch) {
            appendSpan('json-number', numMatch[0]);
            i += numMatch[0].length;
            continue;
        }

        const boolMatch = /^(?:true|false)(?=$|[\s,\]}:])/.exec(rest);
        if (boolMatch) {
            appendSpan('json-boolean', boolMatch[0]);
            i += boolMatch[0].length;
            continue;
        }

        const nullMatch = /^null(?=$|[\s,\]}:])/.exec(rest);
        if (nullMatch) {
            appendSpan('json-null', nullMatch[0]);
            i += nullMatch[0].length;
            continue;
        }

        let j = i + 1;
        while (j < len && !/[\s"{}[\]:,]/.test(text[j])) j++;
        highlight.append(doc.createTextNode(text.slice(i, j)));
        i = j;
    }
}

export function summarizeConfigStatus(settingsState = {state: 'idle'}, envState = {state: 'idle'}) {
    const s = settingsState?.state || 'idle';
    const e = envState?.state || 'idle';

    if (s === 'error' && e === 'error') return {state: 'error', text: 'Помилка збереження'};
    if (s === 'error') return {state: 'error', text: 'Конфігурація: помилка'};
    if (e === 'error') return {state: 'error', text: 'Ключі API: помилка'};
    if (s === 'saving' || e === 'saving') return {state: 'saving', text: 'Зберігається…'};
    if (s === 'loading' || e === 'loading') return {state: 'loading', text: 'Завантаження…'};
    if (s === 'dirty' && e === 'dirty') return {state: 'dirty', text: 'Є незбережені зміни'};
    if (s === 'dirty') return {state: 'dirty', text: 'Конфігурація: не збережено'};
    if (e === 'dirty') return {state: 'dirty', text: 'Ключі API: не збережено'};
    if (s === 'saved' || e === 'saved') return {state: 'saved', text: 'Збережено'};
    return {state: 'idle', text: ''};
}

export function createSettingsJsonEditor({
    input,
    highlight,
    pathEl,
    errorEl,
    saveBtn,
    api,
    onSaved,
    showNotice,
    onStateChange,
}) {
    let loaded = false;
    let savedContent = '';
    let revision = '';
    let loading = false;
    let saving = false;

    function syncScroll() {
        if (!highlight) return;
        highlight.scrollTop = input.scrollTop;
        highlight.scrollLeft = input.scrollLeft;
    }

    function refreshHighlight() {
        if (!highlight) return;
        highlightJsonText(highlight, input.value);
        syncScroll();
        if (typeof requestAnimationFrame === 'function') {
            requestAnimationFrame(syncScroll);
        }
    }

    function report(state, message = '') {
        if (typeof onStateChange === 'function') {
            onStateChange({state, message});
        }
    }

    function setError(message) {
        if (!errorEl) return;
        const text = typeof message === 'string' ? message.trim() : '';
        errorEl.textContent = text;
        errorEl.hidden = !text;
    }

    async function load() {
        if (loaded || loading) return;
        loading = true;
        setError('');
        report('loading', 'Завантаження…');
        input.disabled = true;
        saveBtn.disabled = true;
        try {
            const doc = await api.GetSettingsRaw();
            const content = doc?.content ?? '';
            input.value = content;
            refreshHighlight();
            savedContent = content;
            revision = doc?.revision ?? '';
            if (pathEl) pathEl.textContent = doc?.path ?? '';
            loaded = true;
            input.disabled = false;
            saveBtn.disabled = false;
            report('saved', 'Збережено');
        } catch (error) {
            const message = String(error?.message || error);
            setError(message);
            report('error', message);
        } finally {
            loading = false;
        }
    }

    async function save() {
        if (loading || saving) return false;
        saving = true;
        setError('');
        report('saving', 'Зберігається…');
        saveBtn.disabled = true;
        try {
            const snapshot = input.value;
            const result = await api.SaveSettingsRaw(snapshot, revision);
            if (typeof result?.content === 'string') {
                input.value = result.content;
                refreshHighlight();
                savedContent = result.content;
            } else {
                savedContent = snapshot;
            }
            if (typeof result?.revision === 'string') {
                revision = result.revision;
            }
            if (input.value === savedContent) {
                report('saved', 'Збережено');
            } else {
                report('dirty', 'Є незбережені зміни');
            }
            if (typeof onSaved === 'function') {
                await onSaved(result);
            }
            if (typeof showNotice === 'function') {
                if (result?.restartRequired) {
                    showNotice(SETTINGS_RESTART_NOTICE, {autoHideMs: 0});
                } else {
                    showNotice(SETTINGS_SAVED_NOTICE, {autoHideMs: 4000});
                }
            }
            return true;
        } catch (error) {
            const message = String(error?.message || error);
            setError(message);
            report('error', message);
            return false;
        } finally {
            saving = false;
            saveBtn.disabled = false;
        }
    }

    saveBtn.addEventListener('click', () => { save(); });
    input.addEventListener('input', () => {
        refreshHighlight();
        if (errorEl && !errorEl.hidden) {
            setError('');
        }
        if (loaded && input.value === savedContent) {
            report('saved', 'Збережено');
        } else {
            report('dirty', 'Є незбережені зміни');
        }
    });
    if (highlight) {
        input.addEventListener('scroll', syncScroll);
    }

    function invalidate() {
        if (loaded && !loading && !saving && input.value === savedContent) {
            loaded = false;
        }
    }

    return {load, save, invalidate};
}
