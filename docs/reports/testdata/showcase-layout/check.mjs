import { spawn } from 'node:child_process';
import { mkdtemp, readFile, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { pathToFileURL } from 'node:url';

const [edge, fixtures] = process.argv.slice(2);
if (!edge || !fixtures) throw new Error('Usage: node check.mjs <Edge executable> <fixture directory>');

const profile = await mkdtemp(join(tmpdir(), 'showcase-edge-'));
const browser = spawn(edge, [
    '--headless=new', '--disable-gpu', '--no-first-run',
    '--disable-background-networking', '--proxy-server=127.0.0.1:9',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost',
    ...(process.env.MOVIELIST_FIXTURE_EDGE_NO_SANDBOX === '1' ? ['--no-sandbox'] : []),
    `--user-data-dir=${profile}`, '--remote-debugging-port=0', 'about:blank',
], { windowsHide: true, stdio: ['ignore', 'ignore', 'pipe'] });
let browserLog = '';
browser.stderr.on('data', data => { browserLog += data; });

function inspect(isPublic, width, mode) {
    const errors = [];
    const check = (condition, message) => { if (!condition) errors.push(message); };
    const list = document.getElementById('movieList');
    if (!list.classList.contains(`${mode}-mode`)) document.getElementById('viewToggle').click();
    check(list.classList.contains(`${mode}-mode`), 'view switch failed');
    check(document.documentElement.scrollWidth <= width, `page scrollWidth=${document.documentElement.scrollWidth}`);
    const cards = [...list.querySelectorAll('.card')];
    const rated = list.querySelector('.rating').closest('.card');
    const compact = list.querySelector('.card[data-year="1995"]');
    const unrated = cards.find(card => card !== rated && card !== compact);
    check(cards.length === 3 && !unrated.querySelector('.rating'), 'rating fixture mismatch');
    check(list.querySelectorAll('.file-path-badge').length === (isPublic ? 0 : 3), 'FileLabel visibility in HTML');
    check(!isPublic || !list.innerHTML.includes('SyntheticRated_'), 'public HTML includes synthetic file name');
    const rect = element => element.getBoundingClientRect();
    for (const card of cards) {
        check(rect(card).left >= 0 && rect(card).right <= width, `card extends outside ${width}px`);
        const label = card.querySelector('.file-path-badge');
        if (label?.offsetWidth) check(label.scrollWidth <= label.clientWidth + 1, 'FileLabel overflows');
    }
    if (mode === 'list') {
        for (const card of cards) {
            const poster = card.querySelector('.poster');
            const { width: w, height: h } = rect(poster);
            check(Math.abs(w * 1.5 - h) < 1, `poster box ${w}×${h}`);
            check(getComputedStyle(poster).objectFit === 'contain', 'poster object-fit');
            check(!poster.complete || poster.naturalWidth > 0, 'poster failed to load');
        }
        for (const card of [rated, unrated]) {
            for (const [selector, limit] of [['.details', width <= 600 ? 2 : 3], ['.plot', width <= 600 ? 7 : 5]]) {
                const element = card.querySelector(selector);
                const style = getComputedStyle(element);
                const lines = rect(element).height / Number.parseFloat(style.lineHeight);
                check(Number(style.webkitLineClamp) === limit && Math.abs(lines - limit) < 0.08,
                    `${selector}: ${lines.toFixed(2)} visible lines, expected ${limit}`);
            }
        }
        if (width > 768) {
            const title = card => card.querySelector('.title-ua');
            const genre = rated.querySelector('.genre');
            check(rect(genre).height > Number.parseFloat(getComputedStyle(genre).lineHeight) * 1.5, 'genres do not wrap');
            if (width >= 1024) check(rect(title(rated)).width > 240, 'rated title still uses at most 240px');
            check(rect(title(unrated)).width > rect(title(rated)).width, 'unrated title cannot use rating space');
            check(rect(rated).height > rect(compact).height && rect(compact).height <= 150, 'card growth or compact height');
        }
    }
    check(rect(compact).height > 0, 'compact card is missing');
    const search = document.getElementById('searchInput');
    search.value = 'Самотній маяк';
    search.dispatchEvent(new Event('input'));
    check(cards.filter(card => card.style.display !== 'none').length === 1 && compact.style.display !== 'none', 'search failed');
    document.getElementById('resetBtn').click();
    const sort = document.getElementById('sortSelect');
    sort.value = 'year-asc';
    sort.dispatchEvent(new Event('change'));
    check(list.firstElementChild === compact, 'year sorting failed');
    sort.value = 'year-desc';
    sort.dispatchEvent(new Event('change'));
    const poster = rated.querySelector('.poster');
    poster.click();
    const modal = document.getElementById('imageModal');
    check(modal.style.display === 'flex' && document.getElementById('modalImage').src === poster.src, 'poster modal failed');
    modal.click();
    check(modal.style.display === 'none', 'poster modal did not close');
    const desktop = mode === 'list' && width === 1440;
    return {
        errors,
        geometry: desktop ? ` [cards ${[rated, unrated, compact].map(card => Math.round(rect(card).height)).join('/')}` +
            `px, titles ${[rated, unrated].map(card => Math.round(rect(card.querySelector('.title-ua')).width)).join('/')}px]` : '',
    };
}

let socket;
try {
    let port;
    for (let attempt = 0; !port && browser.exitCode === null && attempt < 120; attempt++) {
        const activePort = await readFile(join(profile, 'DevToolsActivePort'), 'utf8').catch(() => '');
        [port] = activePort.split(/\s+/);
        if (!port) await delay(250);
    }
    if (!port) throw new Error('Edge did not start DevTools');
    const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`, { signal: AbortSignal.timeout(5000) })).json();
    socket = new WebSocket(targets.find(target => target.type === 'page').webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
        const timeout = setTimeout(() => reject(new Error('WebSocket did not open')), 5000);
        socket.addEventListener('open', () => { clearTimeout(timeout); resolve(); }, { once: true });
        socket.addEventListener('error', () => { clearTimeout(timeout); reject(new Error('WebSocket failed')); }, { once: true });
    });
    let id = 0;
    const send = (method, params = {}) => new Promise((resolve, reject) => {
        const request = ++id;
        const handler = event => {
            const message = JSON.parse(event.data);
            if (message.id !== request) return;
            socket.removeEventListener('message', handler);
            clearTimeout(timeout);
            if (message.error) reject(new Error(JSON.stringify(message.error)));
            else resolve(message.result);
        };
        const timeout = setTimeout(() => {
            socket.removeEventListener('message', handler);
            reject(new Error(`${method} timed out`));
        }, 7000);
        socket.addEventListener('message', handler);
        socket.send(JSON.stringify({ id: request, method, params }));
    });
    const evaluate = async expression => {
        const { result, exceptionDetails } = await send('Runtime.evaluate', { expression, returnByValue: true });
        if (exceptionDetails) throw new Error(exceptionDetails.exception.description);
        return result.value;
    };
    for (const name of ['local_index', 'index']) {
        const url = pathToFileURL(join(fixtures, `${name}.html`)).href;
        await send('Page.navigate', { url });
        for (let retry = 0; retry < 40; retry++) {
            if (await evaluate(`location.href === ${JSON.stringify(url)} && document.readyState === 'complete'`)) break;
            if (retry === 39) throw new Error(`Fixture did not load: ${name}`);
            await delay(125);
        }
        for (const width of [1440, 1024, 769, 650, 390, 320]) {
            const height = width <= 768 ? 844 : 900;
            await send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 1, mobile: width <= 768 });
            for (const mode of ['grid', 'list']) {
                const { errors, geometry } = await evaluate(`(${inspect})(${name === 'index'}, ${width}, '${mode}')`);
                console.log(`${name} ${width}px ${mode}: ${errors.length ? errors.join(' | ') : 'PASS'}${geometry}`);
                if (errors.length) process.exitCode = 1;
                if (width === 1440 || width === 390) {
                    const { data } = await send('Page.captureScreenshot', { format: 'png' });
                    await writeFile(join(fixtures, `${name}-${width}-${mode}.png`), Buffer.from(data, 'base64'));
                }
            }
        }
    }
    await send('Browser.close').catch(() => {});
} catch (error) {
    console.error(error.message, browserLog.slice(-4000));
    process.exitCode = 1;
} finally {
    socket?.close();
    if (browser.exitCode === null) browser.kill();
}
