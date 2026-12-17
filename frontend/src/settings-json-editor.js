export const SETTINGS_SAVED_NOTICE = 'Налаштування збережено та застосовано.';
export const SETTINGS_RESTART_NOTICE = 'Налаштування збережено. Щоб застосувати новий шлях БД або постерів, перезапустіть програму.';

export function createSettingsJsonEditor({
    dialog,
    input,
    pathEl,
    errorEl,
    statusEl,
    saveBtn,
    cancelBtn,
    closeBtn,
    returnFocus,
    api,
    onSaved,
    showNotice,
}) {
    let revision = '';
    let loading = false;
    let saving = false;

    function setError(message) {
        if (!errorEl) return;
        const text = typeof message === 'string' ? message.trim() : '';
        errorEl.textContent = text;
        errorEl.hidden = !text;
    }

    function setStatus(message) {
        if (statusEl) statusEl.textContent = message || '';
    }

    function close() {
        if (dialog && typeof dialog.close === 'function' && dialog.open !== false) {
            dialog.close();
        }
    }

    async function open() {
        if (loading) return;
        loading = true;
        setError('');
        setStatus('Завантаження…');
        input.disabled = true;
        saveBtn.disabled = true;
        if (dialog && typeof dialog.showModal === 'function' && !dialog.open) {
            dialog.showModal();
        }
        try {
            const doc = await api.GetSettingsRaw();
            input.value = doc?.content ?? '';
            revision = doc?.revision ?? '';
            if (pathEl) pathEl.textContent = doc?.path ?? '';
            input.disabled = false;
            saveBtn.disabled = false;
            setStatus('');
            if (typeof input.focus === 'function') input.focus();
        } catch (error) {
            setStatus('');
            setError(String(error?.message || error));
        } finally {
            loading = false;
        }
    }

    async function save() {
        if (loading || saving) return false;
        saving = true;
        setError('');
        setStatus('Збереження…');
        saveBtn.disabled = true;
        try {
            const result = await api.SaveSettingsRaw(input.value, revision);
            if (typeof result?.content === 'string') {
                input.value = result.content;
            }
            if (typeof result?.revision === 'string') {
                revision = result.revision;
            }
            setStatus('');
            close();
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
            setStatus('');
            setError(String(error?.message || error));
            return false;
        } finally {
            saving = false;
            saveBtn.disabled = false;
        }
    }

    saveBtn.addEventListener('click', () => { save(); });
    cancelBtn.addEventListener('click', () => { close(); });
    if (closeBtn) {
        closeBtn.addEventListener('click', () => { close(); });
    }
    input.addEventListener('input', () => {
        if (errorEl && !errorEl.hidden) {
            setError('');
        }
    });
    if (dialog) {
        dialog.addEventListener('click', event => {
            if (event.target !== dialog || typeof dialog.getBoundingClientRect !== 'function') return;
            const rect = dialog.getBoundingClientRect();
            if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) {
                close();
            }
        });
        dialog.addEventListener('close', () => {
            if (returnFocus && typeof returnFocus.focus === 'function') {
                returnFocus.focus();
            }
        });
    }

    return {open, save, close};
}
