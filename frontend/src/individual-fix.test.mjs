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
finish({outcome: 'accepted', movie: {...movieA, tmdb_id: 42}});
await pending;
assert.equal(context.fixingFilename, '');
assert.equal(context.allMovies[0].tmdb_id, 42);
assert.equal(context.allMovies[1], movieB);
assert.equal(refreshed.at(-1), movieB.filename);
assert.equal(list.scrollTop, 80);

for (const outcome of ['candidate', 'unresolved', 'busy', 'timeout', 'cancelled', 'error']) {
    const run = context.runIndividualFix(movieA.filename, {filename: movieA.filename});
    finish({outcome});
    await run;
    assert.notEqual(context.individualFixFeedback.get(movieA.filename), 'Розпізнано.');
    assert.equal(context.fixingFilename, '');
}
console.log('individual fix interaction tests passed');
