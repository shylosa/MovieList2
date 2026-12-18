import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {
    createSettingsJsonEditor,
    highlightJsonText,
    summarizeConfigStatus,
    SETTINGS_SAVED_NOTICE,
    SETTINGS_RESTART_NOTICE,
} from './settings-json-editor.js';

function createFixture(apiOverrides = {}) {
    const input = Object.assign(new EventTarget(), {
        value: '',
        disabled: true,
    });
    const pathEl = {textContent: ''};
    const errorEl = {textContent: '', hidden: true};
    const saveBtn = Object.assign(new EventTarget(), {disabled: false});
    const notices = [];
    const states = [];
    let savedCallbacks = 0;

    const api = {
        GetSettingsRaw: async () => ({
            path: '/app/settings.json',
            content: '{\n  "log_level": "info"\n}\n',
            revision: 'rev-1',
        }),
        SaveSettingsRaw: async (content, revision) => ({
            saved: true,
            restartRequired: false,
            restartFields: [],
            content,
            revision: 'rev-2',
        }),
        ...apiOverrides,
    };

    const editor = createSettingsJsonEditor({
        input,
        pathEl,
        errorEl,
        saveBtn,
        api,
        onSaved: async () => { savedCallbacks++; },
        showNotice: (message, options) => { notices.push({message, options}); },
        onStateChange: state => { states.push(state); },
    });

    return {
        input,
        pathEl,
        errorEl,
        saveBtn,
        notices,
        states,
        getSavedCallbacks: () => savedCallbacks,
        editor,
    };
}

// 1. Load fetches raw JSON once, tracks dirty state, shows validation errors inline, and saves cleanly.
{
    let loadCalls = 0;
    let saveCalls = 0;
    const f = createFixture({
        GetSettingsRaw: async () => {
            loadCalls++;
            return {
                path: '/app/settings.json',
                content: '{\n  "log_level": "info"\n}\n',
                revision: 'rev-1',
            };
        },
        SaveSettingsRaw: async (content, revision) => {
            saveCalls++;
            assert.equal(revision, 'rev-1');
            if (content.includes('broken')) {
                throw new Error('Некоректний синтаксис JSON у settings.json');
            }
            return {
                saved: true,
                restartRequired: false,
                restartFields: [],
                content: '{\n  "log_level": "debug"\n}\n',
                revision: 'rev-2',
            };
        },
    });

    await f.editor.load();
    await f.editor.load();
    assert.equal(loadCalls, 1, 're-activating tab must not discard unsaved edits');
    assert.equal(f.input.disabled, false);
    assert.equal(f.saveBtn.disabled, false);
    assert.equal(f.pathEl.textContent, '/app/settings.json');
    assert.match(f.input.value, /"log_level": "info"/);
    assert.equal(f.states.at(-1).state, 'saved');

    // Editing marks dirty; reverting back to saved marks saved again.
    f.input.value = '{ broken';
    f.input.dispatchEvent(new Event('input'));
    assert.equal(f.states.at(-1).state, 'dirty');

    // Invalid JSON shows inline error and keeps dirty content.
    assert.equal(await f.editor.save(), false);
    assert.equal(f.errorEl.hidden, false);
    assert.match(f.errorEl.textContent, /Некоректний синтаксис JSON/);
    assert.equal(f.states.at(-1).state, 'error');
    assert.equal(f.getSavedCallbacks(), 0);
    assert.equal(f.notices.length, 0);

    // Editing clears inline error and marks dirty.
    f.input.value = '{"log_level": "debug"}';
    f.input.dispatchEvent(new Event('input'));
    assert.equal(f.errorEl.hidden, true);
    assert.equal(f.errorEl.textContent, '');
    assert.equal(f.states.at(-1).state, 'dirty');

    // Reverting to original saved content restores saved state.
    f.input.value = '{\n  "log_level": "info"\n}\n';
    f.input.dispatchEvent(new Event('input'));
    assert.equal(f.states.at(-1).state, 'saved');

    // Valid save updates content, marks saved, refreshes views, and shows brief notice.
    f.input.value = '{"log_level": "debug"}';
    f.input.dispatchEvent(new Event('input'));
    assert.equal(await f.editor.save(), true);
    assert.equal(saveCalls, 2);
    assert.equal(f.states.at(-1).state, 'saved');
    assert.equal(f.getSavedCallbacks(), 1);
    assert.equal(f.notices.length, 1);
    assert.equal(f.notices[0].message, SETTINGS_SAVED_NOTICE);
    assert.ok(f.notices[0].options.autoHideMs > 0);
}

// 2. Storage path change (restartRequired: true) shows persistent calm restart notice.
{
    const f = createFixture({
        SaveSettingsRaw: async (content) => ({
            saved: true,
            restartRequired: true,
            restartFields: ['db_path'],
            content,
            revision: 'rev-2',
        }),
    });

    await f.editor.load();
    f.input.value = '{\n  "db_path": "custom.db"\n}\n';
    assert.equal(await f.editor.save(), true);
    assert.equal(f.getSavedCallbacks(), 1);
    assert.equal(f.notices.length, 1);
    assert.equal(f.notices[0].message, SETTINGS_RESTART_NOTICE);
    assert.equal(f.notices[0].options.autoHideMs, 0);
}

// 3. Unified status badge summary tracks both "Конфігурація" and "Ключі API".
{
    assert.deepEqual(summarizeConfigStatus({state: 'idle'}, {state: 'idle'}), {state: 'idle', text: ''});
    assert.deepEqual(summarizeConfigStatus({state: 'saved'}, {state: 'idle'}), {state: 'saved', text: 'Збережено'});
    assert.deepEqual(summarizeConfigStatus({state: 'saved'}, {state: 'saved'}), {state: 'saved', text: 'Збережено'});
    assert.deepEqual(summarizeConfigStatus({state: 'dirty'}, {state: 'saved'}), {state: 'dirty', text: 'Конфігурація: не збережено'});
    assert.deepEqual(summarizeConfigStatus({state: 'saved'}, {state: 'dirty'}), {state: 'dirty', text: 'Ключі API: не збережено'});
    assert.deepEqual(summarizeConfigStatus({state: 'dirty'}, {state: 'dirty'}), {state: 'dirty', text: 'Є незбережені зміни'});
    assert.deepEqual(summarizeConfigStatus({state: 'saving'}, {state: 'saved'}), {state: 'saving', text: 'Зберігається…'});
    assert.deepEqual(summarizeConfigStatus({state: 'error'}, {state: 'saved'}), {state: 'error', text: 'Конфігурація: помилка'});
    assert.deepEqual(summarizeConfigStatus({state: 'saved'}, {state: 'error'}), {state: 'error', text: 'Ключі API: помилка'});
    assert.deepEqual(summarizeConfigStatus({state: 'error'}, {state: 'error'}), {state: 'error', text: 'Помилка збереження'});
}

// 4. Postman-style JSON syntax highlighting classifies keys, strings, numbers, booleans, null, and punctuation safely.
{
    const highlight = {
        children: [],
        replaceChildren() { this.children = []; },
        append(...nodes) { this.children.push(...nodes); },
        ownerDocument: {
            createElement: () => ({className: '', textContent: ''}),
            createTextNode: text => ({textContent: text}),
        },
    };
    const sample = '{\n  "key": "<img src=x>",\n  "count": 42,\n  "ok": true,\n  "empty": null\n}';
    highlightJsonText(highlight, sample);
    const tokens = highlight.children.filter(node => node.className).map(node => [node.className, node.textContent]);
    assert.deepEqual(tokens, [
        ['json-punct', '{'],
        ['json-key', '"key"'],
        ['json-punct', ':'],
        ['json-string', '"<img src=x>"'],
        ['json-punct', ','],
        ['json-key', '"count"'],
        ['json-punct', ':'],
        ['json-number', '42'],
        ['json-punct', ','],
        ['json-key', '"ok"'],
        ['json-punct', ':'],
        ['json-boolean', 'true'],
        ['json-punct', ','],
        ['json-key', '"empty"'],
        ['json-punct', ':'],
        ['json-null', 'null'],
        ['json-punct', '}'],
    ]);
    assert.equal(highlight.children.map(node => node.textContent).join(''), sample);
}

// 5. Trailing newline preservation, scroll sync, and CSS overlay parity prevent line-offset desync on paste.
{
    const highlight = {
        children: [],
        scrollTop: 0,
        scrollLeft: 0,
        replaceChildren() { this.children = []; },
        append(...nodes) { this.children.push(...nodes); },
        ownerDocument: {
            createElement: () => ({className: '', textContent: ''}),
            createTextNode: text => ({textContent: text}),
        },
    };
    const pasted = '{\n  "github_name": "alice",\n  "github_url": "https://github.com/alice/repo",\n  "github_page_url": "https://alice.github.io/repo",\n  "github_pages_branch": "gh-pages"\n}\n';
    const input = Object.assign(new EventTarget(), {value: '', disabled: true, scrollTop: 0, scrollLeft: 0});
    const saveBtn = Object.assign(new EventTarget(), {disabled: false});
    const editor = createSettingsJsonEditor({
        input,
        highlight,
        pathEl: {textContent: ''},
        errorEl: {textContent: '', hidden: true},
        saveBtn,
        api: {
            GetSettingsRaw: async () => ({path: '/app/settings.json', content: pasted, revision: 'rev-1'}),
            SaveSettingsRaw: async (content) => ({saved: true, content, revision: 'rev-2'}),
        },
    });
    await editor.load();
    assert.equal(highlight.children.map(node => node.textContent).join(''), pasted);

    input.scrollTop = 128;
    input.scrollLeft = 24;
    input.dispatchEvent(new Event('scroll'));
    assert.equal(highlight.scrollTop, 128);
    assert.equal(highlight.scrollLeft, 24);

    const css = readFileSync(new URL('./style.css', import.meta.url), 'utf8');
    assert.match(css, /#settings-json-highlight::after,\s*#config-highlight::after\s*\{\s*content:\s*'\\200b';\s*\}/);
    assert.match(css, /#settings-json-highlight,\s*\.settings-json-content\s*\{[^}]*overflow:\s*auto;/);
    assert.match(css, /#config-highlight,\s*#config-content\s*\{[^}]*overflow:\s*auto;/);
}

// 9. invalidate() reloads clean editor after external UI changes (folders/models) without losing dirty edits.
{
    let loadCalls = 0;
    let rawContent = '{\n  "excluded_folders": []\n}\n';
    let rawRev = 'rev-1';
    const f = createFixture({
        GetSettingsRaw: async () => {
            loadCalls++;
            return {path: '/app/settings.json', content: rawContent, revision: rawRev};
        },
    });
    await f.editor.load();
    assert.equal(loadCalls, 1);

    rawContent = '{\n  "excluded_folders": ["D:\\\\TestMovies\\\\Mark"]\n}\n';
    rawRev = 'rev-2';
    f.editor.invalidate();
    await f.editor.load();
    assert.equal(loadCalls, 2);
    assert.match(f.input.value, /Mark/);

    // Dirty edits are preserved even if invalidate() is called.
    f.input.value = '{\n  "log_level": "debug"\n}\n';
    f.input.dispatchEvent(new Event('input'));
    f.editor.invalidate();
    await f.editor.load();
    assert.equal(loadCalls, 2);
    assert.match(f.input.value, /"log_level": "debug"/);
}

console.log('settings.json editor tests passed');
