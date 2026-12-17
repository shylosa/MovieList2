export function createStartupNotice({container, messageEl, dismissBtn, fetchNotice}) {
    let loaded = false;
    let loading = null;
    let dismissed = false;
    let hideTimer = null;

    function clearHideTimer() {
        if (hideTimer !== null) {
            clearTimeout(hideTimer);
            hideTimer = null;
        }
    }

    function dismiss() {
        clearHideTimer();
        dismissed = true;
        if (container) container.hidden = true;
    }

    function show(message, {autoHideMs = 0} = {}) {
        clearHideTimer();
        const text = typeof message === 'string' ? message.trim() : '';
        if (!text) {
            if (container) container.hidden = true;
            return;
        }
        dismissed = false;
        if (messageEl) messageEl.textContent = text;
        if (container) container.hidden = false;
        if (autoHideMs > 0) {
            hideTimer = setTimeout(() => {
                hideTimer = null;
                if (container) container.hidden = true;
            }, autoHideMs);
        }
    }

    if (dismissBtn) {
        dismissBtn.addEventListener('click', dismiss);
    }

    async function load() {
        if (loaded || dismissed) return;
        if (loading) return loading;
        loading = (async () => {
            try {
                const notice = await fetchNotice();
                loaded = true;
                const text = typeof notice?.message === 'string' ? notice.message.trim() : '';
                if (!text || dismissed) {
                    if (container) container.hidden = true;
                    return;
                }
                if (messageEl) messageEl.textContent = text;
                if (container) container.hidden = false;
            } catch (err) {
                console.error('Failed to load startup notice:', err);
            } finally {
                loading = null;
            }
        })();
        return loading;
    }

    return {load, show, dismiss};
}
