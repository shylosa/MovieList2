import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./main.js', import.meta.url), 'utf8');
const start = source.indexOf('const fixOutcomeText =');
const end = source.indexOf('async function runEditorFix', start);
assert.ok(start >= 0 && end > start);

const movieA = {filename: 'A.mkv', tmdb_id: 0};
const movieB = {filename: 'B.mkv', tmdb_id: 12};
const list = {scrollTop: 80};
let bridgeCalls = 0;
let finish;
let selected = movieA.filename;
const refreshed = [];
const context = vm.createContext({
    fixingFilename: '',
    individualFixFeedback: new Map(),
    individualFixCandidates: new Map(),
    allMovies: [movieA, movieB],
    FixIndividual: () => {
        bridgeCalls++;
        return new Promise(resolve => { finish = resolve; });
    },
    refreshRepairViews: () => refreshed.push(selected),
    renderLibrary: () => {},
    renderFilteredMovies: preserve => {
        assert.equal(preserve, true);
        list.scrollTop = 0;
    },
    document: {getElementById: id => {
        assert.equal(id, 'movie-list');
        return list;
    }},
});
vm.runInContext(source.slice(start, end), context);

const pending = context.runIndividualFix(movieA.filename, {filename: movieA.filename});
assert.equal(context.fixingFilename, movieA.filename);
await context.runIndividualFix(movieA.filename, {filename: movieA.filename});
assert.equal(bridgeCalls, 1);
selected = movieB.filename;
finish({outcome: 'accepted_with_review', movie: {...movieA, tmdb_id: 42, needs_review: true}});
await pending;
assert.equal(context.fixingFilename, '');
assert.equal(context.allMovies[0].tmdb_id, 42);
assert.equal(context.allMovies[0].needs_review, true);
assert.equal(context.individualFixFeedback.get(movieA.filename).text, 'Знайдено запис TMDB. Перевірте запропонований збіг.');
assert.equal(context.allMovies[1], movieB);
assert.equal(refreshed.at(-1), movieB.filename);
assert.equal(list.scrollTop, 80);

for (const outcome of ['candidate', 'unresolved', 'busy', 'timeout', 'cancelled', 'error']) {
    const run = context.runIndividualFix(movieA.filename, {filename: movieA.filename});
    finish({outcome});
    await run;
    assert.notEqual(context.individualFixFeedback.get(movieA.filename).text, 'Розпізнано.');
    assert.equal(context.fixingFilename, '');
}
const suggested = context.runIndividualFix(movieA.filename, {filename: movieA.filename});
const hint = {tmdb_id: 21, media_type: 'movie'};
finish({outcome: 'candidate_available', candidate: hint});
await suggested;
assert.equal(context.individualFixCandidates.get(movieA.filename), hint);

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
    EventsOn: (name, handler) => {
        assert.equal(name, 'scan-finished');
        finishEvent = handler;
    },
    scanLifecycleTransition: (scanning, name) => {
        assert.equal(scanning, true);
        assert.equal(name, 'scan-finished');
        return false;
    },
    libraryScan: {disabled: true},
    scanTimerInterval: 42,
    clearInterval: id => assert.equal(id, 42),
    logToConsole: (...line) => activity.push(line),
    cStatus: {},
    setScanState: active => assert.equal(active, false),
    loadStats: () => { statsLoads++; },
    loadMovies: () => { catalogLoads++; },
});
const originalGetElement = context.document.getElementById;
context.document.getElementById = id => {
    if (id === 'library-scan-status') return libraryScanStatus;
    if (id === 'btn-stop-scan') return stop;
    return originalGetElement(id);
};
vm.runInContext(source.slice(eventStart, eventEnd), context);
const cases = [
    ['unchanged', '', 'Не знайдено кращих кандидатів.', ''],
    ['unresolved', '', 'Не вдалося знайти надійного кандидата.', ''],
    ['unresolved', 'not_found', 'Точного збігу в TMDB не знайдено.', 'log-warn'],
    ['error', 'tmdb_error', 'Не вдалося отримати або перевірити дані TMDB.', 'log-error'],
    ['error', 'storage_error', 'Не вдалося прочитати або зберегти запис каталогу.', 'log-error'],
    ['confirmed', '', 'Запис підтверджено.', 'log-success'],
    ['error', 'remote-body-secret', 'Не вдалося завершити виправлення.', 'log-error'],
];
for (const [outcome, reasonCode, message, style] of cases) {
    context.isScanning = true;
    const run = context.runIndividualFix(movieA.filename, {filename: movieA.filename, hint: 'Oculus'});
    finishEvent('Пошук у TMDB', 'individual_fix', outcome, reasonCode);
    finish({outcome, reason_code: reasonCode});
    await run;
    const feedback = context.individualFixFeedback.get(movieA.filename);
    assert.equal(feedback.text, message);
    assert.equal(feedback.style, style);
    assert.equal(context.cStatus.innerText, message);
    assert.deepEqual(activity.at(-1), [`Пошук у TMDB · ${message}`, style]);
    assert.equal(context.isScanning, false);
    assert.equal(refreshed.at(-1), movieB.filename);
    assert.equal(list.scrollTop, 80);
}
assert.equal(activity.length, cases.length);
assert.equal(statsLoads, cases.length);
assert.equal(catalogLoads, 0);
assert.equal(stop.className, 'stop-btn disabled');
assert.equal(libraryScanStatus.hidden, true);
console.log('individual fix interaction tests passed');
