import assert from 'node:assert/strict';
import {createModelTables, modelRows, moveModel} from './model-tables.js';

assert.deepEqual(moveModel(['a', 'b'], 'b', -1), ['b', 'a']);
assert.deepEqual(moveModel(['a', 'b'], 'a', -1), ['a', 'b']);
assert.deepEqual(moveModel(['a', 'b', 'c'], 'c', 1), ['a', 'b', 'c']);
assert.deepEqual(modelRows(['missing', 'b'], ['a', 'b'], true), [
    {name: 'missing', selected: true, unavailable: true},
    {name: 'b', selected: true, unavailable: false},
    {name: 'a', selected: false, unavailable: false},
]);

class Element {
    constructor(tag) { this.tag = tag; this.textContent = ''; this.children = []; this.listeners = {}; this.attrs = {}; }
    append(...nodes) { this.children.push(...nodes); }
    replaceChildren() { this.children = []; }
    setAttribute(name, value) { this.attrs[name] = value; }
    addEventListener(name, handler) { this.listeners[name] = handler; }
    all(tag) { return this.children.flatMap(child => [...(child.tag === tag ? [child] : []), ...child.all(tag)]); }
}
const host = new Element('div');
const docListeners = {};
const doc = {
    getElementById: () => host,
    createElement: tag => new Element(tag),
    addEventListener: (name, handler) => { docListeners[name] = handler; },
};
const flush = async () => { for (let i = 0; i < 10; i++) await new Promise(resolve => setTimeout(resolve, 0)); };
let catalogCalls = 0;
let mistralCatalogCalls = 0;
const saves = [];
let failNextSave = false;
const api = {
    GetModelSelections: async () => ({
        gemini: {current: ['a', 'b', 'c'], configured: true},
        groq: {current: ['g1', 'g2'], configured: false},
        mistral: {current: ['mistral-large-latest'], configured: true},
    }),
    GetAIModelCatalog: async () => { catalogCalls++; return {available: ['b', 'c', 'd']}; },
    GetGroqModelCatalog: async () => { throw new Error('unexpected Groq request'); },
    GetMistralModelCatalog: async () => { mistralCatalogCalls++; return {available: ['mistral-large-latest', 'mistral-small-latest']}; },
    SetProviderModels: async (provider, names) => {
        if (failNextSave) { failNextSave = false; throw new Error('write failed'); }
        saves.push([provider, [...names]]);
    },
};

const controller = createModelTables({api, document: doc});
await controller.load();
assert.equal(catalogCalls, 0, 'навігація не запитує каталоги моделей');
assert.equal(mistralCatalogCalls, 0, 'навігація не запитує каталог Mistral');

const gemini = host.children[0], groq = host.children[1], mistral = host.children[2];
const headingOf = col => col.children[0];
const controlsOf = col => headingOf(col).children[1].children[0];
const requestOf = col => headingOf(col).children[1].children[1];
const statusOf = col => col.children[1].children[1];
const rowsOf = col => col.children[2].children[0].children[1].children;
const rowByName = (col, name) => rowsOf(col).find(tr => tr.children[0].children[0].children[2].textContent === name);
const rankOf = (col, name) => rowByName(col, name).children[0].children[0].children[1].textContent;
const checkOf = (col, name) => rowByName(col, name).children[0].children[0].children[0];
const [gemUp, gemDown] = controlsOf(gemini).children;
const [groqUp, groqDown] = controlsOf(groq).children;

// Початковий стан: модель не вибрана — обидві кнопки неактивні в обох списках.
assert.equal(gemUp.disabled, true);
assert.equal(gemDown.disabled, true);
assert.equal(groqUp.disabled, true);
assert.equal(groqDown.disabled, true);
assert.equal(requestOf(groq).disabled, true, 'groq не налаштований');
assert.equal(requestOf(mistral).disabled, false, 'mistral налаштований');
assert.equal(statusOf(gemini).textContent, '3', 'налаштований провайдер показує лічильник активних моделей');
assert.equal(statusOf(groq).textContent, 'Ключ GROQ_API_KEY не задано');
assert.equal(rankOf(gemini, 'a'), '1');
assert.equal(rankOf(gemini, 'b'), '2');
assert.equal(rankOf(gemini, 'c'), '3');

// Запит каталогу Mistral і додавання другої моделі.
await requestOf(mistral).listeners.click();
assert.equal(mistralCatalogCalls, 1);
assert.equal(statusOf(mistral).textContent, '1 / 2');
assert.equal(rankOf(mistral, 'mistral-small-latest'), '');
assert.match(rowByName(mistral, 'mistral-small-latest').className, /model-row-inactive/);
assert.match(rowByName(mistral, 'mistral-small-latest').className, /model-row-divider/);
checkOf(mistral, 'mistral-small-latest').checked = true;
checkOf(mistral, 'mistral-small-latest').listeners.change();
await flush();
assert.deepEqual(saves.at(-1), ['mistral', ['mistral-large-latest', 'mistral-small-latest']]);
saves.length = 0;

// Запит каталогу Gemini: рядки = current + available, 'a' поза каталогом.
await requestOf(gemini).listeners.click();
assert.equal(catalogCalls, 1);
assert.deepEqual(rowsOf(gemini).map(tr => tr.children[0].children[0].children[2].textContent), ['a', 'b', 'c', 'd']);
assert.equal(gemini.all('small')[0].textContent, 'Немає в отриманому каталозі');

// Вибір рядка 'c' (остання у current): ↑ активна, ↓ неактивна.
rowByName(gemini, 'c').listeners.click();
assert.equal(rowByName(gemini, 'c').className, 'model-row-selected');
assert.equal(gemUp.disabled, false);
assert.equal(gemDown.disabled, true);

// Швидкі послідовні натискання ↑: два кроки вгору, третій — межа без збереження.
const rapid = [gemUp.listeners.click(), gemUp.listeners.click(), gemUp.listeners.click()];
await Promise.all(rapid);
await flush();
assert.deepEqual(saves, [
    ['gemini', ['a', 'c', 'b']],
    ['gemini', ['c', 'a', 'b']],
], 'швидкі натискання не губляться, межа не зберігається');
assert.equal(rowByName(gemini, 'c').className, 'model-row-selected', 'вибір лишається за моделлю');
assert.equal(gemUp.disabled, true, 'перша модель: ↑ неактивна');
assert.equal(gemDown.disabled, false);

// Ручний рух униз повертає порядок і зберігає вибір.
await gemDown.listeners.click();
await flush();
assert.deepEqual(saves.at(-1), ['gemini', ['a', 'c', 'b']]);
assert.equal(rowByName(gemini, 'c').className, 'model-row-selected');

// Checkbox не вибирає рядок і не рухає модель: додаємо 'd' у кінець каскаду.
checkOf(gemini, 'd').checked = true;
checkOf(gemini, 'd').listeners.change();
await flush();
assert.deepEqual(saves.at(-1), ['gemini', ['a', 'c', 'b', 'd']]);
assert.equal(rowByName(gemini, 'c').className, 'model-row-selected', 'checkbox не змінює вибір рядка');
assert.match(controlsOf(gemini).children[0].attrs['aria-label'], /c$/);

// Помилка збереження: стан не розходиться, checkbox повертається до фактичного стану.
failNextSave = true;
checkOf(gemini, 'b').checked = false;
checkOf(gemini, 'b').listeners.change();
await flush();
assert.match(statusOf(gemini).textContent, /write failed/);
assert.equal(checkOf(gemini, 'b').checked, true, 'failed save must restore checkbox');
assert.equal(rowByName(gemini, 'b').children[0].children[0].children[0].checked, true);
assert.equal(rowsOf(gemini).length, 4, 'current не змінився після помилки');

// Якщо вибрана модель зникає зі списку — виділення скидається, кнопки неактивні.
rowByName(gemini, 'a').listeners.click();
assert.equal(rowByName(gemini, 'a').className, 'model-row-selected');
checkOf(gemini, 'a').checked = false; // 'a' поза каталогом, тому зникне зі списку
checkOf(gemini, 'a').listeners.change();
await flush();
assert.equal(rowByName(gemini, 'a'), undefined, 'модель a зникла зі списку');
assert.equal(gemUp.disabled, true);
assert.equal(gemDown.disabled, true);

// Списки незалежні: переміщення в Groq не чіпає Gemini.
rowByName(gemini, 'c').listeners.click();
assert.equal(rowByName(gemini, 'c').className, 'model-row-selected');
rowByName(groq, 'g2').listeners.click();
assert.equal(groqUp.disabled, false);
assert.equal(groqDown.disabled, true);
await groqUp.listeners.click();
await flush();
assert.deepEqual(saves.at(-1), ['groq', ['g2', 'g1']]);
assert.equal(rowByName(gemini, 'c').className, 'model-row-selected', 'вибір Gemini збережений');

// Alt+↑ / Alt+↓ працюють для активного списку.
rowByName(gemini, 'b').listeners.click();
const savesBefore = saves.length;
docListeners.keydown({altKey: true, key: 'ArrowUp', target: {tagName: 'DIV'}, preventDefault() {}});
await flush();
assert.equal(saves.length, savesBefore + 1);
assert.deepEqual(saves.at(-1), ['gemini', ['b', 'c', 'd']], 'Alt+↑ рухає вибрану модель активного списку (gemini)');
groq.listeners.click(); // активним стає Groq
docListeners.keydown({altKey: true, key: 'ArrowDown', target: {tagName: 'DIV'}, preventDefault() {}});
await flush();
assert.deepEqual(saves.at(-1), ['groq', ['g1', 'g2']], 'Alt+↓ рухає вибрану модель списку Groq');
// Без Alt — нічого не відбувається.
const before = saves.length;
docListeners.keydown({altKey: false, key: 'ArrowUp', target: {tagName: 'DIV'}, preventDefault() {}});
await flush();
assert.equal(saves.length, before);

const newGeminiModels = ['gemini-4-carbon', 'gemini-4-hydrogen', 'gemini-4-neon', 'gemini-fixture-future'];
const discoveryHost = new Element('div');
const discoveryController = createModelTables({
    api: {...api, GetAIModelCatalog: async () => ({available: newGeminiModels})},
    document: {...doc, getElementById: () => discoveryHost},
});
await discoveryController.load();
const discoveryGemini = discoveryHost.children[0];
await requestOf(discoveryGemini).listeners.click();
for (const name of newGeminiModels) {
    const checkbox = checkOf(discoveryGemini, name);
    assert.equal(Boolean(checkbox.checked), false);
    checkbox.checked = true;
    checkbox.listeners.change();
    await flush();
}
assert.deepEqual(saves.at(-1), ['gemini', ['a', 'b', 'c', ...newGeminiModels]]);

console.log('model table interaction tests passed');
