import assert from 'node:assert/strict';
import {
    createSettingsJsonEditor,
    SETTINGS_SAVED_NOTICE,
    SETTINGS_RESTART_NOTICE,
} from './settings-json-editor.js';

function createFixture(apiOverrides = {}) {
    const dialog = Object.assign(new EventTarget(), {
        open: false,
        showModal() { this.open = true; },
        close() {
            if (!this.open) return;
            this.open = false;
            this.dispatchEvent(new Event('close'));
        },
        getBoundingClientRect() { return {left: 0, right: 500, top: 0, bottom: 500}; },
    });
    const input = Object.assign(new EventTarget(), {
        value: '',
        disabled: true,
        focused: false,
        focus() { this.focused = true; },
    });
    const pathEl = {textContent: ''};
    const errorEl = {textContent: '', hidden: true};
    const statusEl = {textContent: ''};
    const saveBtn = Object.assign(new EventTarget(), {disabled: false});
    const cancelBtn = Object.assign(new EventTarget(), {disabled: false});
    const closeBtn = Object.assign(new EventTarget(), {disabled: false});
    const returnFocus = {focused: false, focus() { this.focused = true; }};
    const notices = [];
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
        onSaved: async () => { savedCallbacks++; },
        showNotice: (message, options) => { notices.push({message, options}); },
    });

    return {
        dialog,
        input,
        pathEl,
        errorEl,
        statusEl,
        saveBtn,
        cancelBtn,
        closeBtn,
        returnFocus,
        notices,
        getSavedCallbacks: () => savedCallbacks,
        editor,
    };
}

// 1. Open loads raw JSON, displays validation errors inline without closing, clears error on edit, and saves cleanly.
{
    let saveCalls = 0;
    const f = createFixture({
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

    await f.editor.open();
    assert.equal(f.dialog.open, true);
    assert.equal(f.input.disabled, false);
    assert.equal(f.pathEl.textContent, '/app/settings.json');
    assert.match(f.input.value, /"log_level": "info"/);

    // Invalid JSON shows inline error and keeps modal open.
    f.input.value = '{ broken';
    assert.equal(await f.editor.save(), false);
    assert.equal(f.dialog.open, true, 'modal must stay open on validation error');
    assert.equal(f.errorEl.hidden, false);
    assert.match(f.errorEl.textContent, /Некоректний синтаксис JSON/);
    assert.equal(f.getSavedCallbacks(), 0);
    assert.equal(f.notices.length, 0);

    // Editing clears inline error.
    f.input.value = '{"log_level": "debug"}';
    f.input.dispatchEvent(new Event('input'));
    assert.equal(f.errorEl.hidden, true);
    assert.equal(f.errorEl.textContent, '');

    // Valid save closes modal, refreshes views, and shows brief calm confirmation.
    assert.equal(await f.editor.save(), true);
    assert.equal(saveCalls, 2);
    assert.equal(f.dialog.open, false);
    assert.equal(f.returnFocus.focused, true);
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

    await f.editor.open();
    f.input.value = '{\n  "db_path": "custom.db"\n}\n';
    assert.equal(await f.editor.save(), true);
    assert.equal(f.dialog.open, false);
    assert.equal(f.getSavedCallbacks(), 1);
    assert.equal(f.notices.length, 1);
    assert.equal(f.notices[0].message, SETTINGS_RESTART_NOTICE);
    assert.equal(f.notices[0].options.autoHideMs, 0);
}

// 3. Cancel closes modal without saving and restores focus.
{
    let saveCalled = false;
    const f = createFixture({
        SaveSettingsRaw: async () => { saveCalled = true; return {saved: true}; },
    });

    await f.editor.open();
    assert.equal(f.dialog.open, true);
    f.cancelBtn.dispatchEvent(new Event('click'));
    assert.equal(f.dialog.open, false);
    assert.equal(saveCalled, false);
    assert.equal(f.returnFocus.focused, true);
}

console.log('settings.json editor tests passed');
