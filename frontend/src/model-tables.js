export function modelRows(current, available, fetched) {
    const selected = new Set(current);
    const catalog = new Set(available);
    return [...new Set([...current, ...available])].map(name => ({
        name, selected: selected.has(name), unavailable: fetched && !catalog.has(name)
    }));
}

export function moveModel(current, name, offset) {
    const next = [...current];
    const index = next.indexOf(name), target = index + offset;
    if (index >= 0 && target >= 0 && target < next.length) [next[index], next[target]] = [next[target], next[index]];
    return next;
}

export function createModelTables({api, document: doc = document}) {
    const host = doc.getElementById('models-content');
    const columns = {};
    let activeProvider = 'gemini';
    let loadPromise;
    let loaded = false;
    function element(tag, text, className) {
        const node = doc.createElement(tag);
        if (text) node.textContent = text;
        if (className) node.className = className;
        return node;
    }
    // Alt+↑ / Alt+↓ переміщують вибрану модель активного списку (Gemini, Groq або Mistral).
    if (typeof doc.addEventListener === 'function') {
        doc.addEventListener('keydown', event => {
            if (!event.altKey || (event.key !== 'ArrowUp' && event.key !== 'ArrowDown')) return;
            const tag = event.target && event.target.tagName;
            if (tag === 'TEXTAREA' || tag === 'SELECT' || (tag === 'INPUT' && event.target.type !== 'checkbox')) return;
            const column = columns[activeProvider];
            if (!column) return;
            event.preventDefault();
            column.move(event.key === 'ArrowUp' ? -1 : 1);
        });
    }
    const providerMeta = {
        gemini: {
            envKey: 'GEMINI_API_KEY',
            role: '1 · Основний',
            caption: 'Основний каскад · порядок зверху вниз',
            fetchCatalog: () => api.GetAIModelCatalog(),
        },
        groq: {
            envKey: 'GROQ_API_KEY',
            role: '2 · Резерв після Gemini',
            caption: 'Резерв після Gemini · порядок зверху вниз',
            fetchCatalog: () => api.GetGroqModelCatalog(),
        },
        mistral: {
            envKey: 'MISTRAL_API_KEY',
            role: '3 · Резерв після Groq',
            caption: 'Резерв після Groq · порядок зверху вниз',
            fetchCatalog: () => api.GetMistralModelCatalog(),
        },
    };
    function buildColumn(provider, title, selections) {
        const meta = providerMeta[provider];
        const state = selections[provider] || {current: [], configured: false};
        let current = [...(state.current || [])];
        let available = [], fetched = false, busy = false, fetching = false;
        let selectedModel = null;
        let selectedRow = null;
        let statusMessage = state.configured ? '' : `Ключ ${meta.envKey} не задано`;
        // Послідовний ланцюжок: швидкі клікі не губляться й не переставляють оновлення.
        let queue = Promise.resolve();

        const column = element('section', '', 'folder-column');
        const heading = element('div', '', 'folder-column-heading');
        const controls = element('div', '', 'model-order-controls');
        const up = element('button', '↑'); up.type = 'button';
        const down = element('button', '↓'); down.type = 'button';
        up.addEventListener('click', () => move(-1));
        down.addEventListener('click', () => move(1));
        controls.append(up, down);
        const request = element('button', 'Оновити', 'model-refresh-btn'); request.type = 'button';
        request.title = 'Запитати доступні моделі з API';
        request.setAttribute('aria-label', 'Запитати доступні моделі');
        const headingActions = element('div', '', 'folder-heading-actions');
        headingActions.append(controls, request);
        const subheader = element('div', '', 'model-column-meta');
        const roleLabel = element('span', meta.role, 'model-column-role');
        const status = element('span', '', 'model-provider-status');
        status.setAttribute('role', 'status');
        subheader.append(roleLabel, status);
        heading.append(element('h3', title), headingActions);
        const scroll = element('div', '', 'folder-table-scroll');
        const table = element('table', '', 'folder-table model-table');
        const caption = element('caption', meta.caption, 'sr-only');
        const body = element('tbody'); table.append(caption, body); scroll.append(table);
        column.append(heading, subheader, scroll);
        column.addEventListener('click', () => { activeProvider = provider; });

        function defaultStatusText() {
            if (!state.configured) return `Ключ ${meta.envKey} не задано`;
            return fetched ? `${current.length} / ${available.length}` : `${current.length}`;
        }

        function render() {
            const rows = modelRows(current, available, fetched);
            // Список оновився: виділення живе лише для моделі, що ще є у списку.
            if (selectedModel && !rows.some(row => row.name === selectedModel)) selectedModel = null;
            const index = selectedModel ? current.indexOf(selectedModel) : -1;
            up.disabled = index <= 0;
            down.disabled = index < 0 || index >= current.length - 1;
            up.title = selectedModel ? `Вище: ${selectedModel}` : 'Спочатку виберіть модель у списку';
            down.title = selectedModel ? `Нижче: ${selectedModel}` : 'Спочатку виберіть модель у списку';
            up.setAttribute('aria-label', `Вище в списку${selectedModel ? `: ${selectedModel}` : ''}`);
            down.setAttribute('aria-label', `Нижче в списку${selectedModel ? `: ${selectedModel}` : ''}`);
            request.disabled = fetching || busy || !state.configured;
            status.textContent = statusMessage || defaultStatusText();
            body.replaceChildren();
            selectedRow = null;
            let activeRank = 0;
            let sawActive = false;
            let dividerAdded = false;
            for (const row of rows) {
                const tr = element('tr');
                const classes = [];
                if (row.name === selectedModel) classes.push('model-row-selected');
                if (row.selected) {
                    activeRank++;
                    sawActive = true;
                } else {
                    classes.push('model-row-inactive');
                    if (sawActive && !dividerAdded) {
                        classes.push('model-row-divider');
                        dividerAdded = true;
                    }
                }
                tr.className = classes.join(' ');
                tr.tabIndex = 0;
                tr.setAttribute('role', 'button');
                tr.setAttribute('aria-pressed', String(row.name === selectedModel));
                tr.setAttribute('aria-label', `Вибрати модель ${row.name}`);
                const cell = element('td');
                const check = element('input'); check.type = 'checkbox'; check.checked = row.selected;
                check.disabled = busy || fetching || (!row.selected && row.unavailable) || (row.selected && current.length === 1);
                check.setAttribute('aria-label', `Увімкнути модель ${row.name}`);
                // Checkbox — лише ввімкнення/вимкнення, не вибір рядка для переміщення.
                check.addEventListener('click', event => event.stopPropagation());
                check.addEventListener('change', () => {
                    const want = check.checked, name = row.name;
                    enqueue(list => want ? (list.includes(name) ? list : [...list, name]) : list.filter(item => item !== name));
                });
                const choice = element('div', '', 'model-choice');
                const rank = element('span', row.selected ? String(activeRank) : '', 'model-rank');
                choice.append(check, rank, element('span', row.name, 'model-name'));
                cell.append(choice);
                if (row.unavailable) cell.append(element('small', 'Немає в отриманому каталозі', 'model-unavailable'));
                tr.append(cell);
                tr.addEventListener('click', () => { selectedModel = row.name; render(); });
                tr.addEventListener('keydown', event => {
                    if ((event.key === 'Enter' || event.key === ' ') && event.target === tr) {
                        event.preventDefault(); selectedModel = row.name; render();
                    }
                });
                if (row.name === selectedModel) selectedRow = tr;
                body.append(tr);
            }
            if (!body.children.length) { const row = element('tr'), cell = element('td', 'Моделі не вибрано'); cell.colSpan = 1; row.append(cell); body.append(row); }
            // Не повертаємо прокрутку на початок; лише під утримуємо вибраний рядок у видимій зоні.
            if (selectedRow && typeof selectedRow.scrollIntoView === 'function') selectedRow.scrollIntoView({block: 'nearest', behavior: 'smooth'});
        }

        function enqueue(mutate) {
            const run = queue.then(async () => {
                const next = mutate(current);
                if (!next || next === current) return;
                busy = true; statusMessage = 'Збереження…'; render();
                try {
                    await api.SetProviderModels(provider, next);
                    current = next;
                    statusMessage = 'Збережено';
                } catch (error) {
                    // current не змінюємо: UI залишається консистентним із фактичним станом.
                    statusMessage = `Не вдалося зберегти: ${error}`;
                } finally { busy = false; render(); }
            });
            queue = run.catch(() => {});
            return run;
        }

        function move(offset) {
            if (!selectedModel) return Promise.resolve();
            return enqueue(list => {
                const index = list.indexOf(selectedModel), target = index + offset;
                if (index < 0 || target < 0 || target >= list.length) return null;
                return moveModel(list, selectedModel, offset);
            });
        }

        request.addEventListener('click', async () => {
            if (fetching || busy) return;
            fetching = true; statusMessage = 'Запит…'; render();
            try {
                const catalog = await meta.fetchCatalog();
                available = catalog.available || []; fetched = true;
                statusMessage = available.length ? '' : 'Немає сумісних моделей';
            } catch (error) { statusMessage = `Помилка каталогу: ${error}`; }
            finally { fetching = false; render(); }
        });

        render();
        return {column, move};
    }
    async function load() {
        if (loaded) return;
        if (loadPromise) return loadPromise;
        loadPromise = (async () => {
            const selections = await api.GetModelSelections();
            host.replaceChildren(); host.className = 'folder-columns model-columns';
            for (const [provider, title] of [['gemini', 'Google Gemini'], ['groq', 'Groq'], ['mistral', 'Mistral AI']]) {
                columns[provider] = buildColumn(provider, title, selections);
                host.append(columns[provider].column);
            }
            loaded = true;
        })();
        try { await loadPromise; } finally { loadPromise = null; }
    }
    async function reload() {
        if (!loaded) return;
        loaded = false;
        return load();
    }
    return {load, reload};
}
