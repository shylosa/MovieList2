import assert from 'node:assert/strict';
import {createStartupNotice} from './startup-notice.js';

// 1. Shows calm notice once when recovery message is returned, ignores duplicate load(), and stays hidden after dismiss.
{
    const container = {hidden: true};
    const messageEl = {textContent: ''};
    const dismissBtn = new EventTarget();
    let calls = 0;
    const notice = createStartupNotice({
        container,
        messageEl,
        dismissBtn,
        fetchNotice: async () => {
            calls++;
            return {
                code: 'settings_recovered',
                message: 'Не вдалося прочитати settings.json — створено новий файл зі стандартними налаштуваннями. Попередню копію збережено як settings.json.bak.',
            };
        },
    });

    await Promise.all([notice.load(), notice.load()]);
    await notice.load();
    assert.equal(calls, 1, 'startup notice must only be fetched once');
    assert.equal(container.hidden, false);
    assert.match(messageEl.textContent, /settings\.json\.bak/);

    dismissBtn.dispatchEvent(new Event('click'));
    assert.equal(container.hidden, true);
    await notice.load();
    assert.equal(container.hidden, true, 'dismissed notice must not reappear');
    assert.equal(calls, 1);
}

// 2. Stays hidden when there is no startup notice.
{
    const container = {hidden: true};
    const messageEl = {textContent: ''};
    const dismissBtn = new EventTarget();
    const notice = createStartupNotice({
        container,
        messageEl,
        dismissBtn,
        fetchNotice: async () => ({}),
    });

    await notice.load();
    assert.equal(container.hidden, true);
    assert.equal(messageEl.textContent, '');
}

// 3. Retries cleanly if an early startup fetch fails before runtime is ready.
{
    const container = {hidden: true};
    const messageEl = {textContent: ''};
    const dismissBtn = new EventTarget();
    let attempt = 0;
    const notice = createStartupNotice({
        container,
        messageEl,
        dismissBtn,
        fetchNotice: async () => {
            attempt++;
            if (attempt === 1) throw new Error('runtime not ready');
            return {code: 'settings_recovered', message: 'Відновлено settings.json'};
        },
    });

    const origError = console.error;
    console.error = () => {};
    try {
        await notice.load();
    } finally {
        console.error = origError;
    }
    assert.equal(container.hidden, true);
    await notice.load();
    assert.equal(container.hidden, false);
    assert.equal(messageEl.textContent, 'Відновлено settings.json');
}

// 4. Programmatic show() displays calm restart notice and supports auto-hide confirmations.
{
    const container = {hidden: true};
    const messageEl = {textContent: ''};
    const dismissBtn = new EventTarget();
    const notice = createStartupNotice({
        container,
        messageEl,
        dismissBtn,
        fetchNotice: async () => ({}),
    });

    notice.show('Налаштування збережено. Щоб застосувати новий шлях БД або постерів, перезапустіть програму.');
    assert.equal(container.hidden, false);
    assert.match(messageEl.textContent, /перезапустіть програму/);

    dismissBtn.dispatchEvent(new Event('click'));
    assert.equal(container.hidden, true);

    notice.show('Налаштування збережено та застосовано.', {autoHideMs: 15});
    assert.equal(container.hidden, false);
    await new Promise(resolve => setTimeout(resolve, 35));
    assert.equal(container.hidden, true);
}

console.log('startup notice tests passed');
