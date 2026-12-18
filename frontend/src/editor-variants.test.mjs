import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { candidateSearchPayload, candidateStatus } from './editor-state.js';

const source = readFileSync(new URL('./main.js', import.meta.url), 'utf8');
const pending = [];
const node = (tag, className, textContent) => ({
    tag, className, textContent, children: [], attributes: {},
    replaceChildren() { this.children = []; },
    appendChild(child) { this.children.push(child); },
    setAttribute(name, value) { this.attributes[name] = value; },
    focus() { this.focused = true; },
});
const context = vm.createContext({
    editorActiveFilename: '', editorVariants: null, updateEditorVariants: null, repairingFilename: '',
    hintsCache: {}, mediaTypesCache: {},
    editorElement: node, candidateSearchPayload, candidateStatus,
    renderEditorCandidate: (filename, candidate) => ({filename, id: candidate.tmdb_id}),
    SearchTMDBVariants: payload => new Promise((resolve, reject) => pending.push({payload, resolve, reject})),
});
vm.runInContext(
    source.slice(source.indexOf('function setEditorActiveFilename('), source.indexOf('function renderEditorInspector(')) +
    source.slice(source.indexOf('function clearEditorVariants('), source.indexOf('function renderEditorCandidate(')),
    context,
);
for (const caller of ['async function loadMovies(', 'function refreshRepairViews(']) {
    assert.match(source.slice(source.indexOf(caller), source.indexOf('\n}', source.indexOf(caller))), /renderEditorInspector\(\)/);
}
assert.match(source.slice(source.indexOf('function renderEditorInspector('), source.indexOf('function clearEditorVariants(')), /mountEditorVariants\(movie\.filename, candidatesButton, candidatesPanel\)/);
const inspectorBody = source.slice(source.indexOf('function renderEditorInspector('), source.indexOf('function clearEditorVariants('));
assert.match(inspectorBody, /Назва, рік або підказка \(наприклад: Жінки, 2008 або 2008\)/);
assert.match(inspectorBody, /event\.key === 'Enter'/);
assert.doesNotMatch(inspectorBody, /Виправити запис|runIndividualFix|FixIndividual/);
assert.doesNotMatch(source, /movie-ai-fix|FixIndividual|runIndividualFix/);

const mount = filename => {
    const button = node('button');
    const panel = node('div');
    context.mountEditorVariants(filename, button, panel);
    return {
        button, panel,
        ids: () => panel.children.filter(item => item.id).map(item => [item.filename, item.id]),
        message: () => panel.children.find(item => item.tag === 'p')?.textContent,
        close: () => panel.children.find(item => item.tag === 'button').onclick(),
    };
};
const reply = (request, ...ids) => request.resolve({candidates: ids.map(tmdb_id => ({tmdb_id}))});

context.setEditorActiveFilename('A.mkv');
let view = mount('A.mkv');
const first = view.button.onclick();
assert.equal(view.button.disabled, true);
assert.match(view.message(), /Пошук/);
view = mount('A.mkv');
assert.equal(view.button.disabled, true);
reply(pending.shift(), 42);
await first;
assert.equal(view.button.disabled, false);
assert.deepEqual(view.ids(), [['A.mkv', 42]]);
view = mount('A.mkv');
assert.deepEqual(view.ids(), [['A.mkv', 42]]);

const older = view.button.onclick();
const oldReply = pending.shift();
context.hintsCache['A.mkv'] = 'New hint';
context.clearEditorVariants('A.mkv');
const newer = view.button.onclick();
const newReply = pending.shift();
assert.equal(newReply.payload.title, 'New hint');
reply(newReply, 92);
await newer;
reply(oldReply, 43);
await older;
assert.deepEqual(view.ids(), [['A.mkv', 92]]);

context.hintsCache['A.mkv'] = '2008';
context.clearEditorVariants('A.mkv');
const yearOnly = view.button.onclick();
const yearReply = pending.shift();
assert.equal(yearReply.payload.title, '2008');
reply(yearReply, 12154);
await yearOnly;
assert.deepEqual(view.ids(), [['A.mkv', 12154]]);

const beforeSwitch = view.button.onclick();
const aReply = pending.shift();
context.setEditorActiveFilename('B.mkv');
view = mount('B.mkv');
const secondFile = view.button.onclick();
const bReply = pending.shift();
reply(aReply, 43);
await beforeSwitch;
assert.equal(view.button.disabled, true);
assert.deepEqual(view.ids(), []);
reply(bReply, 123);
await secondFile;
assert.deepEqual(view.ids(), [['B.mkv', 123]]);

for (const [error, text] of [['TMDB timeout', 'Помилка пошуку'], ['context canceled', 'Пошук скасовано']]) {
    const search = view.button.onclick();
    pending.shift().reject(error);
    await search;
    assert.match(view.message(), new RegExp(text));
    assert.equal(view.button.disabled, false);
}
const empty = view.button.onclick();
reply(pending.shift());
await empty;
assert.equal(view.message(), 'Нічого не знайдено');

const beforeClose = view.button.onclick();
const closedReply = pending.shift();
view.close();
assert.equal(view.button.focused, true);
assert.equal(view.button.disabled, false);
reply(closedReply, 7);
await beforeClose;
assert.deepEqual(view.ids(), []);
const beforeInspectorClose = view.button.onclick();
const closedInspectorReply = pending.shift();
context.setEditorActiveFilename('');
context.setEditorActiveFilename('B.mkv');
view = mount('B.mkv');
reply(closedInspectorReply, 8);
await beforeInspectorClose;
assert.deepEqual(view.ids(), []);
console.log('editor variants interaction tests passed');
