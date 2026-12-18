import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { fixPayload, scanLifecycleTransition } from './editor-state.js';

const source = readFileSync(new URL('./main.js', import.meta.url), 'utf8');

// Single-item "Fix with AI" UI and FixIndividual wiring must be removed.
assert.doesNotMatch(source, /\bFixIndividual\b/);
assert.doesNotMatch(source, /\brunIndividualFix\b/);
assert.doesNotMatch(source, /id="movie-ai-fix"/);
assert.doesNotMatch(source, /✦ Виправити запис/);

// Batch AI fix modal markup and FixSelected flow must remain intact.
assert.match(source, /id="editor-batch-open"/);
assert.match(source, /id="editor-batch-panel"/);
assert.match(source, /id="editor-batch-fix"/);
assert.match(source, /\bFixSelected\b/);

const runFixStart = source.indexOf('async function runEditorFix(');
const runFixEnd = source.indexOf('// Вбудоване підтвердження', runFixStart);
assert.ok(runFixStart >= 0 && runFixEnd > runFixStart);

const fixCalls = [];
let selectionUpdated = 0;
let batchClosed = 0;
let switchedTab = null;
const context = vm.createContext({
    fixPayload,
    hintsCache: {'A.mkv': 'The Women, 2008', 'B.mkv': ''},
    mediaTypesCache: {'A.mkv': 'movie', 'B.mkv': 'auto'},
    checkedCache: new Set(['A.mkv', 'B.mkv']),
    FixSelected: async selected => {
        fixCalls.push(selected);
    },
    updateEditorSelection: () => { selectionUpdated++; },
    closeEditorBatchPanel: () => { batchClosed++; },
    switchTab: (tab, title) => { switchedTab = {tab, title}; },
    alert: msg => { throw new Error(`unexpected alert: ${msg}`); },
});
vm.runInContext(source.slice(runFixStart, runFixEnd), context);

await context.runEditorFix(context.checkedCache);
assert.equal(fixCalls.length, 1);
assert.deepEqual(fixCalls[0], [
    {filename: 'A.mkv', hint: 'The Women, 2008', media_type: 'movie'},
    {filename: 'B.mkv', hint: '', media_type: 'auto'},
]);
assert.equal(context.checkedCache.size, 0);
assert.equal(Object.keys(context.hintsCache).length, 0);
assert.equal(Object.keys(context.mediaTypesCache).length, 0);
assert.equal(selectionUpdated, 1);
assert.equal(batchClosed, 1);
assert.deepEqual(switchedTab, {tab: 'overview', title: 'Виправлення'});

// Verify scan-finished handler still updates scan state, stats, and catalog for scans and batch fixes.
const eventStart = source.indexOf("EventsOn('scan-finished'");
const eventEnd = source.indexOf("EventsOn('movie-updated'", eventStart);
assert.ok(eventStart >= 0 && eventEnd > eventStart);

let finishEvent;
let statsLoads = 0;
let catalogLoads = 0;
const libraryScanStatus = {hidden: false};
const activity = [];
const stop = {className: ''};
Object.assign(context, {
    isScanning: true,
    EventsOn: (name, handler) => {
        assert.equal(name, 'scan-finished');
        finishEvent = handler;
    },
    scanLifecycleTransition,
    libraryScan: {disabled: true},
    scanTimerInterval: 42,
    clearInterval: id => assert.equal(id, 42),
    logToConsole: (...line) => activity.push(line),
    cStatus: {},
    setScanState: active => assert.equal(active, false),
    loadStats: () => { statsLoads++; },
    loadMovies: () => { catalogLoads++; },
    document: {
        getElementById: id => {
            if (id === 'library-scan-status') return libraryScanStatus;
            if (id === 'btn-stop-scan') return stop;
            throw new Error(`unexpected element ${id}`);
        },
    },
});
vm.runInContext(source.slice(eventStart, eventEnd), context);

finishEvent('Успішно виправлено: 2; не виправлено: 0');
assert.equal(context.isScanning, false);
assert.equal(context.cStatus.innerText, 'Готово');
assert.equal(statsLoads, 1);
assert.equal(catalogLoads, 1);
assert.equal(stop.className, 'stop-btn disabled');
assert.equal(libraryScanStatus.hidden, true);
assert.equal(activity.length, 1);
console.log('simplified edit card and batch fix tests passed');
