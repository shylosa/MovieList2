import { createModelTables } from './model-tables.js';
import './style.css';
import { bindSettingsMenu } from './settings-menu.js';
import { createFolderTables } from './folder-tables.js';
import { createConfigEditor } from './config-editor.js';
import { createSettingsJsonEditor, summarizeConfigStatus } from './settings-json-editor.js';
import { bindAboutDialog } from './about-dialog.js';
import { createStartupNotice } from './startup-notice.js';

import { GetAppVersion, GetMovies, GetStats, RunScan, StopScan, GetAIModelCatalog, GetGroqModelCatalog, GetMistralModelCatalog, GetModelSelections, SetProviderModels, OpenLogs, FixSelected, SearchTMDBVariants, ConfirmTMDBCandidate, ConfirmMovieReview, GetTMDBCandidateDetails, SyncToCloud, SyncToGitHub, OpenShowcase, OpenSheet, OpenGoogleSheet, OpenGitHubRepo, OpenGitHubPage, OpenURL, DeleteMovie, GetScanFolders, SetScanFolders, SelectScanFolder, SelectExcludedFolder, SetExcludedFolders, GetEnvConfig, SaveEnvConfig, GetSettingsRaw, SaveSettingsRaw, GetStartupNotice } from '../wailsjs/go/main/App.js';
import { Quit, WindowMinimise, WindowToggleMaximise, EventsOn } from '../wailsjs/runtime/runtime.js';
import logoUrl from './assets/images/appicon.png';
import noPosterUrl from './assets/images/no-poster.jpg';
import { metadataValues, matchesCollectionSearch } from './metadata.js';
import { createMetadataPopover } from './metadata-popover.js';
import { RepairMetadata } from '../wailsjs/go/main/App.js';
import { candidateConfirmPayload, candidateSearchPayload, fixPayload, reviewReasonLabel, mediaTypeLabel, candidateTMDBURL, formatRuntime, formatTMDBRating, candidateStatus, scanLifecycleTransition, cacheEditorValue, filterAndSortEditorMovies, shouldKeepEditorInspector, applyMetadataRepair, updateEditorSelection as changeEditorSelection, nextEditorFilenameAfterRemoval, adjacentEditorFilename, shouldHandleEditorArrowKey, editorRowActionKind } from './editor-state.js';

document.querySelector('#app').innerHTML = `
  <div class="titlebar">
      <div class="titlebar-title" style="display: flex; align-items: center;">
          <img src="${logoUrl}" alt="logo" style="width: 16px; height: 16px; margin-right: 8px; border-radius: 4px; pointer-events: none;">
          MovieList <span id="app-version" style="margin-left: 8px; color: var(--text-dim); font-size: 11px;">?</span>
      </div>
      <div class="titlebar-controls">
          <div class="control-btn" id="btn-min">─</div>
          <div class="control-btn" id="btn-max">□</div>
          <div class="control-btn close" id="btn-close">✕</div>
      </div>
  </div>

  <div class="layout">
    <div class="sidebar">
        <div class="sidebar-header">
            <div class="header-flag">MovieList</div>
        </div>

        <nav class="sidebar-primary" aria-label="Основна навігація">
            <button type="button" class="nav-btn active" id="btn-library"><span class="nav-icon">▦</span> Бібліотека</button>
            <button type="button" class="nav-btn" id="btn-overview"><span class="nav-icon">◫</span> Активність<span id="activity-indicator" hidden aria-label="Виконується операція">●</span></button>
            <button type="button" class="nav-btn" id="btn-editor"><span class="nav-icon">✎</span> Редактор</button>
            <button type="button" class="nav-btn" id="btn-exports"><span class="nav-icon">↗</span> Експорт і синхронізація</button>
        </nav>
        <div class="sidebar-bottom">
            <button type="button" class="nav-btn" id="btn-folders"><span class="nav-icon">▱</span> Папки сканування</button>
            <div class="settings-anchor">
                <div id="settings-menu" class="settings-menu" hidden>
                    <button type="button" id="btn-config">⚙ Конфігурація</button>
                    <button type="button" id="btn-models">✦ Моделі ШІ</button>
                    <button type="button" id="btn-logs">☷ Папка з логами</button>
                    <hr>
                    <button type="button" id="btn-about">Про MovieList</button>
                </div>
                <button type="button" class="nav-btn" id="btn-settings" aria-expanded="false" aria-controls="settings-menu"><span class="nav-icon">⚙</span> Налаштування</button>
            </div>
        </div>
    </div>
    <div class="main-area library-active">
        <div id="startup-notice" class="startup-notice" role="status" aria-live="polite" hidden>
            <span class="startup-notice-icon" aria-hidden="true">ℹ</span>
            <span id="startup-notice-message" class="startup-notice-message"></span>
            <button type="button" id="startup-notice-dismiss" class="startup-notice-dismiss" aria-label="Закрити сповіщення" title="Закрити">✕</button>
        </div>
        <div id="panel-library" class="panel active">
            <div class="library-heading">
                <div><h1>Моя бібліотека</h1></div>
                <div class="library-heading-actions">
                    <input id="library-search" type="search" placeholder="Пошук фільмів і серіалів…" aria-label="Пошук у бібліотеці">
                    <button id="library-scan" class="primary-button" type="button">Сканувати</button>
                </div>
            </div>
            <div class="library-stats">
                <div class="library-stat"><span>Усього</span><strong id="library-total">—</strong></div>
                <div class="library-stat"><span>Фільми</span><strong id="library-movies">—</strong></div>
                <div class="library-stat"><span>Серіали</span><strong id="library-series">—</strong></div>
                <button id="library-review-open" class="library-stat review-stat" type="button" disabled title="Немає записів, що потребують перевірки"><span>Потребують перевірки</span><strong id="library-review">—</strong></button>
            </div>
            <div id="library-scan-status" class="library-scan-status" hidden>
                <div class="library-scan-copy"><strong id="library-scan-label">Сканування…</strong><span id="library-scan-file">Пошук файлів і метаданих…</span></div>
                <div class="library-progress-track"><div id="library-progress-fill"></div></div>
                <button id="library-stop" type="button">Зупинити</button>
            </div>
            <div class="library-controls">
                <div class="library-filters" role="group" aria-label="Фільтр бібліотеки">
                    <button class="filter-chip active" data-filter="all" type="button">Усі</button>
                    <button class="filter-chip" data-filter="movie" type="button">Фільми</button>
                    <button class="filter-chip" data-filter="tv" type="button">Серіали</button>
                    <button class="filter-chip" data-filter="no-poster" type="button">Без постера</button>
                </div>
                <label class="library-sort-label">Сортувати: <select id="library-sort"><option value="added">За датою додавання</option><option value="title">За назвою</option><option value="year">За роком</option><option value="rating">За рейтингом</option></select></label>
            </div>
            <div id="library-grid" class="library-grid" aria-live="polite"></div>
            <div class="library-footer"><span id="library-last-scan">Останнє сканування: —</span></div>
        </div>
        <div id="panel-movie" class="panel movie-view">
            <div class="movie-view-top">
                <button id="movie-back" class="movie-back" type="button" aria-label="Повернутися до бібліотеки" title="Повернутися до бібліотеки">
                    <svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true"><path d="M19 12H5m7 7-7-7 7-7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg>
                </button>
                <div class="movie-view-actions">
                    <button id="movie-edit" class="primary-button" type="button">Редагувати запис</button>
                </div>
            </div>
            <div class="movie-view-body">
                <div class="movie-view-art"><img id="movie-poster" alt="" /></div>
                <div class="movie-view-info">
                    <div class="movie-status-row"><div id="movie-status" class="movie-status"></div><button id="movie-quick-confirm" class="movie-confirm" type="button" hidden>✓ Підтвердити</button></div>
                    <h1 id="movie-title"></h1>
                    <p id="movie-original-title" class="movie-original-title" hidden></p>
                    <div id="movie-facts" class="movie-facts"></div>
                    <section class="movie-section"><h2>Про фільм</h2><p id="movie-plot"></p></section>
                    <section id="movie-cast-section" class="movie-section" hidden><h2>У ролях</h2><p id="movie-cast"></p></section>
                    <section class="movie-section movie-file-section"><h2>Файл</h2><p id="movie-file-path"></p></section>
                </div>
            </div>
        </div>
        <div id="panel-overview" class="panel">
            <h1>Активність</h1>
            <p class="section-description">Перебіг сканування, виправлень та експорту.</p>
            <div id="scan-progress-area" class="scan-progress-area">
                <div class="progress-wrap" id="progress-wrap">
                    <div id="progress-bar" class="progress-bar"></div>
                </div>

                <button type="button" id="btn-stop-scan" class="stop-btn disabled" title="Зупинити сканування">
                    <svg viewBox="0 0 24 24" width="24" height="24">
                        <circle cx="12" cy="12" r="10" stroke="currentColor" stroke-width="2" fill="none" />
                        <rect x="8" y="8" width="8" height="8" fill="currentColor" />
                    </svg>
                </button>
            </div>

            <div class="console-outer">
                <div class="console-header">
                    <span>Перебіг операцій</span>
                    <div style="display: flex; gap: 10px; align-items: center;">
                        <span id="scan-timer" style="font-family: monospace; font-size: 14px; color: #4ade80;">00:00</span>
                        <span id="console-status">Очікування...</span>
                    </div>
                </div>
                <div class="console-body" id="console-body"><div id="welcome-message">Вітаю у MovieList! Система готова до роботи.</div></div>
            </div>
        </div>

        <div id="panel-folders" class="panel settings-panel">
            <h1>Папки сканування</h1>
            <p class="section-description">Зміни зберігаються автоматично й застосовуються під час наступного сканування. Видалення зі списку не видаляє файли з диска.</p>
            <div class="folder-columns">
                <section class="folder-column" aria-labelledby="scan-folders-heading">
                    <div class="folder-column-heading"><h2 id="scan-folders-heading">Сканувати <span id="scan-count">0</span></h2><button type="button" id="add-scan-folder" class="primary-button">+ Додати папку</button></div>
                    <div class="folder-table-scroll"><table class="folder-table" aria-label="Папки для сканування"><thead><tr><th scope="col">Папка</th><th scope="col"><span class="sr-only">Дії</span></th></tr></thead><tbody id="scan-rows"></tbody></table></div>
                </section>
                <section class="folder-column" aria-labelledby="excluded-folders-heading">
                    <div class="folder-column-heading"><h2 id="excluded-folders-heading">Виключити <span id="excluded-count">0</span></h2><button type="button" id="add-excluded-folder" class="primary-button">+ Додати папку</button></div>
                    <div class="folder-table-scroll"><table class="folder-table" aria-label="Виключені папки"><thead><tr><th scope="col">Папка</th><th scope="col"><span class="sr-only">Дії</span></th></tr></thead><tbody id="excluded-rows"></tbody></table></div>
                </section>
            </div>
            <p id="folders-status" role="status"></p>
        </div>
        <div id="panel-exports" class="panel settings-panel">
            <h1>Експорт і синхронізація</h1>
            <p class="section-description">Передайте каталог у таблицю або відкрийте його як HTML-вітрину.</p>
            <section class="settings-card"><h2>Google Sheets</h2><p>Каталог у Google Таблицях.</p>
                <div class="settings-actions"><button type="button" id="btn-sync" class="primary-button">Синхронізувати</button><button type="button" id="btn-open-sheet">Відкрити таблицю</button></div>
            </section>
            <section class="settings-card"><h2>GitHub Pages</h2><p>Публікація мобільної HTML-вітрини.</p>
                <div class="settings-actions"><button type="button" id="btn-sync-github" class="primary-button"><span class="nav-label">Опублікувати</span><span class="nav-spinner" aria-hidden="true"></span></button><button type="button" id="btn-open-page">Відкрити сайт</button><button type="button" id="btn-open-project">Репозиторій</button></div>
            </section>
            <section class="settings-card"><h2>Локальна HTML-вітрина</h2><p>Окремий HTML-каталог із локальними постерами, створений після обробки бібліотеки.</p>
                <button type="button" id="btn-showcase">Відкрити вітрину</button>
            </section>
            <p id="exports-status" role="status"></p>
        </div>
        <div id="panel-models" class="panel settings-panel"><h1>Моделі ШІ</h1><p id="models-status" role="status"></p><div id="models-content"></div></div>
        <div id="panel-config" class="panel settings-panel config-panel">
            <div class="config-heading">
                <div class="config-tabs" role="tablist" aria-label="Розділи конфігурації">
                    <button type="button" id="config-tab-settings" class="config-tab active" role="tab" aria-selected="true" aria-controls="config-pane-settings">Конфігурація</button>
                    <button type="button" id="config-tab-env" class="config-tab" role="tab" aria-selected="false" aria-controls="config-pane-env">Ключі API</button>
                </div>
                <div class="config-header-meta">
                    <span id="settings-json-path" class="section-description config-file-path"></span>
                    <span id="config-path" class="section-description config-file-path" hidden></span>
                    <span id="config-status" class="config-status-badge" role="status" data-state="idle"></span>
                </div>
            </div>
            <div id="config-pane-settings" class="config-pane active" role="tabpanel" aria-labelledby="config-tab-settings">
                <div class="settings-json-surface"><pre id="settings-json-highlight" aria-hidden="true"></pre><textarea id="settings-json-content" class="settings-json-content" aria-label="Вміст файла settings.json" spellcheck="false" autocomplete="off" autocapitalize="off" wrap="off" disabled></textarea></div>
                <div id="settings-json-error" class="settings-json-error" role="alert" hidden></div>
                <div class="settings-json-footer">
                    <p class="settings-json-hint">Безпечні параметри застосовуються одразу після збереження; зміна шляхів БД або постерів потребує перезапуску.</p>
                    <div class="settings-json-actions">
                        <button type="button" id="settings-json-save" class="primary-button">Зберегти</button>
                    </div>
                </div>
            </div>
            <div id="config-pane-env" class="config-pane" role="tabpanel" aria-labelledby="config-tab-env" hidden>
                <div class="config-surface"><pre id="config-highlight" aria-hidden="true"></pre><textarea id="config-content" aria-label="Вміст файла .env" spellcheck="false" autocomplete="off" autocapitalize="off" wrap="off" disabled></textarea></div>
                <div class="settings-json-footer">
                    <p class="settings-json-hint">Файл .env зберігає API-ключі та налаштування Google Sheets; зміни набудуть чинності після перезапуску.</p>
                    <div class="settings-json-actions">
                        <button type="button" id="config-save" class="primary-button" disabled>Зберегти</button>
                    </div>
                </div>
            </div>
        </div>
        <dialog id="about-dialog" class="about-dialog" aria-labelledby="about-title">
            <button type="button" id="about-close" class="about-close" aria-label="Закрити" autofocus>×</button>
            <img src="${logoUrl}" alt="" class="about-logo">
            <h2 id="about-title">MovieList <span id="about-version"></span></h2>
            <p>Каталог локальної колекції фільмів і серіалів.</p>
            <a href="#" id="sidebar-author-link">© 2026 shylosa</a>
        </dialog>
        <div id="panel-editor" class="panel">
            <div class="editor-toolbar">
                <div class="editor-heading"><h1>Редактор</h1><span id="editor-count">—</span><span id="editor-confirm-toast" class="editor-confirm-toast" role="status" aria-live="polite" hidden></span></div>
                <div class="editor-search">
                    <span aria-hidden="true">⌕</span>
                    <input type="text" id="search-input" placeholder="Назва або файл…" aria-label="Пошук у редакторі" />
                    <button id="search-clear" type="button" aria-label="Очистити пошук" title="Очистити пошук" hidden>✕</button>
                </div>
                <label class="editor-sort-label">Сортувати <select id="editor-sort"><option value="title">За назвою</option><option value="year">За роком</option><option value="rating">За рейтингом</option><option value="filename">За файлом</option><option value="added">За додаванням</option></select></label>
            </div>
            <div class="editor-filters" role="group" aria-label="Фільтр редактора">
                <button class="editor-filter active" data-filter="all" type="button">Усі</button>
                <button class="editor-filter" data-filter="review" type="button">Потребують перевірки</button>
                <button class="editor-filter" data-filter="unresolved" type="button">Нерозпізнані</button>
                <label class="editor-select-all-label" title="Вибрати всі записи поточного списку"><input id="editor-select-all" class="row-cb" type="checkbox" aria-label="Вибрати всі записи поточного списку"> Вибрати всі</label>
            </div>
            <div class="editor-workspace">
                <div class="editor-list-area">
                    <div id="movie-list" aria-label="Записи колекції">Завантаження...</div>
                </div>
                <aside id="editor-inspector" class="editor-inspector" aria-label="Вибраний запис">
                    <div id="editor-inspector-content" class="editor-inspector-content"></div>
                    <div id="editor-inspector-feedback" class="inspector-confirm-banner" role="status" aria-live="polite" hidden></div>
                </aside>
            </div>
            <div id="editor-bulk" class="editor-bulk" hidden>
                <span id="editor-selected-count"></span>
                <button id="editor-clear-selection" type="button">Скасувати вибір</button>
                <button id="editor-batch-open" type="button">✦ Уточнити й виправити</button>
                <button id="btn-delete-selected" class="btn-danger" type="button">Видалити вибрані</button>
            </div>
            <div id="editor-batch-panel" class="editor-batch-panel" hidden>
                <section class="editor-batch-dialog" role="dialog" aria-modal="true" aria-labelledby="editor-batch-title">
                    <div class="editor-batch-heading"><div><h2 id="editor-batch-title">Пакетне уточнення</h2><p>Для кожного файлу вкажіть власну назву або IMDb ID.</p></div><button id="editor-batch-close" type="button" aria-label="Закрити пакетне уточнення" title="Закрити">✕</button></div>
                    <div class="editor-batch-tools"><label>Тип для всіх <select id="editor-batch-type"><option value="">Не змінювати</option><option value="auto">Авто</option><option value="movie">Фільм</option><option value="tv">Серіал</option></select></label><button id="editor-batch-apply-type" type="button">Застосувати тип</button></div>
                    <div id="editor-batch-list" class="editor-batch-list"></div>
                    <div class="editor-batch-footer"><span id="editor-batch-count"></span><button id="editor-batch-fix" class="primary-button" type="button">✦ Запустити виправлення</button></div>
                </section>
            </div>
        </div>
    </div>
  </div>
`;

const btnStop = document.getElementById('btn-stop-scan');
const libraryScan = document.getElementById('library-scan');

// ЗАМОК: Змінна, що стежить, чи йде зараз сканування
let isScanning = false;

function setScanState(active) {
    document.getElementById('activity-indicator').hidden = !(active || isGitHubSyncing);
    folderTables.setScanning(active);
    libraryScan.disabled = active;
    libraryScan.setAttribute('aria-busy', String(active));
}

function setStopButtonState(state) {
    if (btnStop) btnStop.className = `stop-btn ${state}`;
}

setStopButtonState('disabled'); // Початковий стан

// 🔴 Клік по кнопці СТОП
btnStop.addEventListener('click', async (e) => {
    e.stopPropagation(); // КРИТИЧНО: Блокує натискання елементів під кнопкою!

    if (!isScanning) return; // Якщо не скануємо, кнопка не працює

    setStopButtonState('stopping'); // Стає Жовтою

    try {
        await StopScan(); // Відправляємо сигнал в Go
    } catch (err) {
        console.error("Помилка при спробі зупинки:", err);
    }
});
document.getElementById('library-stop').addEventListener('click', () => btnStop.click());

// 🟢 Клік по кнопці Сканувати
libraryScan.addEventListener('click', async (e) => {
    e.preventDefault();
    e.stopPropagation();

    if (isScanning || libraryScan.disabled) return; // Guard against double clicks while waiting for scan-started.
    libraryScan.disabled = true;

    switchTab('library', 'Бібліотека');

    document.getElementById('progress-bar').style.width = '0%';

    try {
        await RunScan();
    } catch (err) {
        console.error("Помилка сканування:", err);
        isScanning = false;
        setScanState(false);
        setStopButtonState('disabled');
    } finally {
        if (!isScanning) {
            libraryScan.disabled = false;
        }
    }
});

// --- КЕРУВАННЯ ВІКНОМ ---
document.getElementById('btn-min').onclick = WindowMinimise;
document.getElementById('btn-max').onclick = WindowToggleMaximise;
document.getElementById('btn-close').onclick = Quit;

// --- НАВІГАЦІЯ ТА КНОПКИ ---
const switchTab = (tab) => {
    inspectorMetadataPopover.hide();
    document.querySelectorAll('.panel').forEach(p => p.classList.remove('active'));
    document.querySelectorAll('.nav-btn').forEach(b => b.classList.remove('active'));

    document.getElementById(`panel-${tab}`).classList.add('active');
    document.getElementById(`btn-${tab}`)?.classList.add('active');
    document.getElementById('btn-settings').classList.toggle('active', ['models', 'config'].includes(tab));
    if (['models', 'exports', 'config', 'folders'].includes(tab)) {
        const heading = document.querySelector(`#panel-${tab} h1`) || document.querySelector(`#panel-${tab} .config-tab.active`) || document.getElementById(`panel-${tab}`);
        if (heading) {
            heading.tabIndex = -1;
            heading.focus();
        }
    }
    document.querySelector('.main-area').classList.toggle('library-active', tab === 'library');

};

// Прив'язка кнопок
document.getElementById('btn-library').onclick = () => { switchTab('library', 'Бібліотека'); loadMovies(); };
document.getElementById('btn-overview').onclick = () => switchTab('overview', 'Активність');
document.getElementById('btn-sync').onclick = () => {
    runExport('Синхронізація Google Sheets', SyncToCloud, document.getElementById('btn-sync'));
};

const btnSyncGitHub = document.getElementById('btn-sync-github');
let isGitHubSyncing = false;

function setGitHubSyncBusy(busy) {
    isGitHubSyncing = busy;
    if (!btnSyncGitHub) return;
    btnSyncGitHub.disabled = busy;
    document.getElementById('activity-indicator').hidden = !(busy || isScanning);
    btnSyncGitHub.classList.toggle('disabled', busy);
    btnSyncGitHub.classList.toggle('syncing', busy);
}

btnSyncGitHub.onclick = () => {
    if (isGitHubSyncing) return;
    runExport('Публікація GitHub Pages', SyncToGitHub, btnSyncGitHub);
};
document.getElementById('btn-open-sheet').onclick = () => {
    OpenGoogleSheet();
};

const btnOpenProject = document.getElementById('btn-open-project');
if (btnOpenProject) {
    btnOpenProject.onclick = () => {
        OpenGitHubRepo();
    };
}
document.getElementById('sidebar-author-link').addEventListener('click', event => {
    event.preventDefault();
    OpenGitHubRepo();
});

const btnOpenPage = document.getElementById('btn-open-page');
if (btnOpenPage) {
    btnOpenPage.onclick = () => {
        OpenGitHubPage();
    };
}

document.getElementById('btn-showcase').onclick = () => {
    runExport('Локальна HTML-вітрина', OpenShowcase, document.getElementById('btn-showcase'));
};
document.getElementById('btn-editor').onclick = () => {
    editorFilter = 'all';
    closeEditorInspector();
    switchTab('editor', 'Редактор');
    loadMovies();
};
document.getElementById('library-review-open').onclick = () => {
    editorFilter = 'review';
    document.getElementById('search-input').value = '';
    closeEditorInspector();
    switchTab('editor', 'Редактор');
    renderFilteredMovies();
};

document.getElementById('btn-logs').onclick = OpenLogs;

const settingsButton = document.getElementById('btn-settings');
const settingsMenu = document.getElementById('settings-menu');
bindSettingsMenu(settingsButton, settingsMenu);
document.getElementById('btn-exports').onclick = () => switchTab('exports', 'Експорт і синхронізація');
bindAboutDialog(document.getElementById('about-dialog'), document.getElementById('btn-about'), document.getElementById('about-close'), settingsButton);
const configStatusBadge = document.getElementById('config-status');
let settingsEditorState = {state: 'idle', message: ''};
let envEditorState = {state: 'idle', message: ''};
function updateConfigBadge() {
    const summary = summarizeConfigStatus(settingsEditorState, envEditorState);
    configStatusBadge.textContent = summary.text;
    configStatusBadge.dataset.state = summary.state;
}
const configEditor = createConfigEditor({
    input: document.getElementById('config-content'),
    path: document.getElementById('config-path'),
    highlight: document.getElementById('config-highlight'),
    saveBtn: document.getElementById('config-save'),
    api: {GetEnvConfig, SaveEnvConfig},
    onStateChange: state => {
        envEditorState = state;
        updateConfigBadge();
    },
});
const settingsJsonEditor = createSettingsJsonEditor({
    input: document.getElementById('settings-json-content'),
    highlight: document.getElementById('settings-json-highlight'),
    pathEl: document.getElementById('settings-json-path'),
    errorEl: document.getElementById('settings-json-error'),
    saveBtn: document.getElementById('settings-json-save'),
    api: {GetSettingsRaw, SaveSettingsRaw},
    onSaved: async () => {
        await Promise.allSettled([modelTables.reload(), folderTables.load()]);
    },
    showNotice: (message, options) => startupNotice.show(message, options),
    onStateChange: state => {
        settingsEditorState = state;
        updateConfigBadge();
    },
});
const configTabSettings = document.getElementById('config-tab-settings');
const configTabEnv = document.getElementById('config-tab-env');
const configPaneSettings = document.getElementById('config-pane-settings');
const configPaneEnv = document.getElementById('config-pane-env');
const settingsJsonPathEl = document.getElementById('settings-json-path');
const configPathEl = document.getElementById('config-path');
let activeConfigTab = 'settings';
async function activateConfigTab(tabName) {
    activeConfigTab = tabName;
    const isSettings = tabName === 'settings';
    configTabSettings.classList.toggle('active', isSettings);
    configTabSettings.setAttribute('aria-selected', String(isSettings));
    configTabEnv.classList.toggle('active', !isSettings);
    configTabEnv.setAttribute('aria-selected', String(!isSettings));
    configPaneSettings.classList.toggle('active', isSettings);
    configPaneSettings.hidden = !isSettings;
    configPaneEnv.classList.toggle('active', !isSettings);
    configPaneEnv.hidden = isSettings;
    settingsJsonPathEl.hidden = !isSettings;
    configPathEl.hidden = isSettings;
    if (isSettings) {
        await settingsJsonEditor.load();
    } else {
        await configEditor.load();
    }
}
configTabSettings.onclick = () => { activateConfigTab('settings'); };
configTabEnv.onclick = () => { activateConfigTab('env'); };
document.getElementById('btn-config').onclick = async () => {
    switchTab('config', 'Конфігурація');
    await activateConfigTab('settings');
};

async function runExport(label, action, button) {
    const status = document.getElementById('exports-status');
    button.disabled = true;
    status.textContent = `${label}…`;
    try { await action(); if (button !== btnSyncGitHub) status.textContent = `${label}: перебіг і результат — в Активності.`; }
    catch (error) { status.textContent = `${label}: ${error}`; }
    finally { button.disabled = button === btnSyncGitHub ? isGitHubSyncing : false; }
}

const folderTables = createFolderTables({
    api: {GetScanFolders, SetScanFolders, SetExcludedFolders, SelectScanFolder, SelectExcludedFolder},
    onChanged: () => settingsJsonEditor.invalidate(),
});
document.getElementById('btn-folders').onclick = async () => {
    switchTab('folders', 'Папки сканування');
    try { await folderTables.load(); }
    catch (error) { document.getElementById('folders-status').textContent = String(error); }
};

const modelTables = createModelTables({
    api: {GetModelSelections, GetAIModelCatalog, GetGroqModelCatalog, GetMistralModelCatalog, SetProviderModels},
    onChanged: () => settingsJsonEditor.invalidate(),
});
document.getElementById('btn-models').onclick = async () => {
 switchTab('models', 'Моделі ШІ');
 document.getElementById('models-status').textContent = '';
 try { await modelTables.load(); }
 catch (error) { document.getElementById('models-status').textContent = String(error); }
};

// --- ФУНКЦІЇ ДЛЯ КОНСОЛІ ТА ПРОГРЕСУ ---
const consoleBody = document.getElementById('console-body');
// 🟢 ЗМІНА 1: Тепер ми керуємо новим загальним контейнером (де є і смужка, і кнопка)
const pbArea = document.getElementById('scan-progress-area');
const pb = document.getElementById('progress-bar');
const cStatus = document.getElementById('console-status');

let followActivity = true;
consoleBody.addEventListener('scroll', () => { followActivity = consoleBody.scrollHeight - consoleBody.scrollTop - consoleBody.clientHeight < 40; });

function logToConsole(text, className = "") {
    const line = document.createElement('div');
    if (className) line.className = className;
    line.innerText = text;
    consoleBody.appendChild(line);
    if (followActivity) consoleBody.scrollTop = consoleBody.scrollHeight;
}

// --- ПРИЙОМ ПОДІЙ ВІД GO (МАГІЯ WAILS) ---
let scanTimerInterval;
let scanStartTime;

EventsOn('scan-started', () => {
	isScanning = scanLifecycleTransition(isScanning, 'scan-started');
    document.getElementById('library-scan-status').hidden = false;
    document.getElementById('library-scan-label').textContent = 'Сканування…';
    document.getElementById('library-scan-file').textContent = 'Пошук файлів і метаданих…';
    document.getElementById('library-progress-fill').style.width = '0%';
    libraryScan.disabled = true;
    followActivity = true;
    consoleBody.innerHTML = ""; // Чистимо консоль
    logToConsole("🚀 Запуск процесу...");

    // 🟢 ЗМІНА 2: Використовуємо "flex", щоб кнопка СТОП рівно стояла праворуч
    pbArea.style.display = "flex";
    pb.style.width = "0%";
    cStatus.innerText = "У процесі...";
    document.getElementById("scan-timer").innerText = "00:00";
    scanStartTime = Date.now();

    scanTimerInterval = setInterval(() => {
        const diffInSeconds = Math.floor((Date.now() - scanStartTime) / 1000);
        const m = String(Math.floor(diffInSeconds / 60)).padStart(2, '0');
        const s = String(diffInSeconds % 60).padStart(2, '0');
        document.getElementById("scan-timer").innerText = `${m}:${s}`;
    }, 1000);

    // 🟢 ЗМІНА 3: Робимо кнопку СТОП активною (червоною) на старті
    const btnStop = document.getElementById('btn-stop-scan');
    if (btnStop) btnStop.className = "stop-btn active";

    setScanState(true);
});

EventsOn('scan-progress', (data) => {
    // data містить { current, total, filename } з нашого app.go
    const percent = data.total > 0 ? Math.min(100, data.current / data.total * 100) : 0;
    pb.style.width = percent + "%";
    document.getElementById('library-progress-fill').style.width = percent + '%';
    document.getElementById('library-scan-label').textContent = `Сканування: ${Math.round(percent)}% · ${data.current} із ${data.total}`;
    document.getElementById('library-scan-file').textContent = data.filename || 'Обробка файлів…';
    logToConsole(`[${data.current}/${data.total}] Обробка: ${data.filename}`);
});

EventsOn('log-message', (msg) => {
    logToConsole(msg);
});

EventsOn('github-sync-started', () => {
    setGitHubSyncBusy(true);
    document.getElementById('exports-status').textContent = 'Публікація GitHub Pages…';
    cStatus.innerText = 'GitHub Pages...';
    logToConsole('📱 Синхронізація мобільної вітрини...');
});

EventsOn('github-sync-finished', (data) => {
    setGitHubSyncBusy(false);
    const success = data && data.success;
    const message = (data && data.message) ? data.message : (success ? '✅ Готово' : '❌ Помилка синхронізації');
    document.getElementById('exports-status').textContent = message;
    logToConsole(message, success ? 'log-success' : 'log-warn');
    cStatus.innerText = success ? 'Готово' : 'Помилка';
});

EventsOn('scan-finished', (msg, scope) => {
	isScanning = scanLifecycleTransition(isScanning, 'scan-finished');
    document.getElementById('library-scan-status').hidden = true;
    libraryScan.disabled = false;
    clearInterval(scanTimerInterval);
    if (scope === 'scan_incomplete') logToConsole(msg, "log-warn");
    else logToConsole(`\n✅ ${msg}`, "log-success");
    cStatus.innerText = scope === 'scan_incomplete' ? "Сканування не завершено" : "Готово";

    // 🟢 ЗМІНА 4: Робимо кнопку СТОП знову сірою після завершення (або скасування)
    const btnStop = document.getElementById('btn-stop-scan');
    if (btnStop) btnStop.className = "stop-btn disabled";
    setScanState(false);
    loadStats(); // Оновлюємо картки
    loadMovies();
});

EventsOn('movie-updated', (data) => {
	const filename = data && data.filename;
	if (filename) loadMovies(filename);
	loadStats();
});


// --- ЗАВАНТАЖЕННЯ ДАНИХ ---
async function loadStats() {
    try {
        console.log("📊 Завантаження статистики...");
        const stats = await GetStats();
        console.log("📊 Статистика отримана:", stats);

        document.getElementById('library-total').textContent = Number(stats.total || 0).toLocaleString('uk-UA');
        const reviewCount = Number(stats.unrec || 0) + Number(stats.suspicious || 0);
        document.getElementById('library-review').textContent = reviewCount.toLocaleString('uk-UA');
        const reviewButton = document.getElementById('library-review-open');
        reviewButton.disabled = !(reviewCount > 0);
        reviewButton.title = reviewCount > 0 ? 'Відкрити проблемні файли в Редакторі' : 'Немає записів, що потребують перевірки';
        document.getElementById('library-last-scan').textContent = `Останнє сканування: ${stats.last || '—'}`;
    } catch (e) {
        console.error("❌ Помилка при завантаженні статистики:", e);
    }
}

// --- ЛОГІКА РЕДАКТОРА ---
let allMovies = []; // Зберігаємо список глобально для швидкого пошуку
let libraryFilter = 'all';

function needsReview(movie) { return !movie.tmdb_id || movie.needs_review; }

// Швидке підтвердження поточної TMDB identity: один клік — без TMDB/AI запитів.
const confirmingReviewFilenames = new Set();
let editorConfirmFeedbackTimer = null;

function clearEditorConfirmFeedback() {
    if (editorConfirmFeedbackTimer) {
        clearTimeout(editorConfirmFeedbackTimer);
        editorConfirmFeedbackTimer = null;
    }
    const inspectorBanner = document.getElementById('editor-inspector-feedback');
    if (inspectorBanner) { inspectorBanner.hidden = true; inspectorBanner.textContent = ''; }
    const headerToast = document.getElementById('editor-confirm-toast');
    if (headerToast) { headerToast.hidden = true; headerToast.textContent = ''; }
}

function showEditorConfirmFeedback(title, { inInspector = false } = {}) {
    clearEditorConfirmFeedback();
    const text = `✓ Підтверджено: «${title}»`;
    const target = document.getElementById(inInspector ? 'editor-inspector-feedback' : 'editor-confirm-toast');
    if (!target) return;
    target.textContent = text;
    target.title = text;
    target.hidden = false;
    editorConfirmFeedbackTimer = setTimeout(() => {
        target.hidden = true;
        target.textContent = '';
        editorConfirmFeedbackTimer = null;
    }, 3000);
}

function scrollActiveEditorRowIntoView() {
    if (!editorActiveFilename) return;
    const rows = document.querySelectorAll('#movie-list .movie-row');
    for (const row of rows) {
        if (row.dataset.filename === editorActiveFilename) {
            row.scrollIntoView({ block: 'nearest' });
            break;
        }
    }
}

async function confirmMovieIdentity(movie, button) {
    if (confirmingReviewFilenames.has(movie.filename)) return;
    confirmingReviewFilenames.add(movie.filename);
    const label = button.textContent;
    const isIconButton = button.classList.contains('editor-row-confirm');
    button.disabled = true;
    if (!isIconButton) button.textContent = '…';
    try {
        const visibleBefore = [...visibleEditorMovies];
        const wasInspecting = editorActiveFilename === movie.filename;
        const updated = await ConfirmMovieReview(movie.filename, movie.tmdb_id, movie.media_type);
        allMovies = allMovies.map(item => item.filename === movie.filename
            ? { ...updated, file_label: updated.file_label || item.file_label, file_path: updated.file_path || item.file_path }
            : item);
        const confirmedTitle = updated.title_ua || updated.title_en || movie.title_ua || movie.title_en || movie.file_label || movie.filename;
        renderLibrary();
        const query = document.getElementById('search-input').value;
        const sort = document.getElementById('editor-sort').value;
        const visibleAfter = filterAndSortEditorMovies(allMovies, query, editorFilter, sort);
        let autoAdvanced = false;
        if (wasInspecting && !visibleAfter.some(item => item.filename === movie.filename)) {
            const nextFilename = nextEditorFilenameAfterRemoval(visibleBefore, visibleAfter, movie.filename);
            if (nextFilename) {
                setEditorActiveFilename(nextFilename);
                autoAdvanced = true;
            }
        }
        renderFilteredMovies(true);
        if (autoAdvanced || wasInspecting) renderEditorInspector();
        if (autoAdvanced) scrollActiveEditorRowIntoView();
        if (document.getElementById('panel-editor').classList.contains('active')) {
            showEditorConfirmFeedback(confirmedTitle, { inInspector: wasInspecting });
        }
        if (document.getElementById('panel-movie').classList.contains('active') && activeMovieFilename === movie.filename) renderMovieView(allMovies.find(item => item.filename === movie.filename));
        await loadStats();
    } catch (error) {
        button.disabled = false;
        if (!isIconButton) button.textContent = label;
        alert(`Не вдалося підтвердити запис: ${error}`);
    } finally {
        confirmingReviewFilenames.delete(movie.filename);
    }
}

function safePosterURL(value) {
    try {
        const url = new URL(value);
        return url.protocol === 'https:' && url.hostname === 'image.tmdb.org' ? url.href : noPosterUrl;
    } catch { return noPosterUrl; }
}

let activeMovieFilename = '';
let movieReturnTab = 'library';
let repairingFilename = '';
const metadataRepairFeedback = new Map();
const inspectorMetadataPopover = createMetadataPopover();

function metadataButton(value, className) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = `metadata-link ${className}`;
    button.textContent = value;
    button.title = `Знайти у бібліотеці: ${value}`;
    button.onclick = event => {
        event.stopPropagation();
        document.getElementById('library-search').value = value;
        libraryFilter = 'all';
        document.querySelectorAll('.filter-chip').forEach(chip => chip.classList.toggle('active', chip.dataset.filter === 'all'));
        switchTab('library', 'Бібліотека');
        renderLibrary();
    };
    return button;
}

function renderMovieView(movie) {
    const title = movie.title_ua || movie.title_en || movie.file_label || 'Невідомий запис';
    const poster = document.getElementById('movie-poster');
    poster.src = safePosterURL(movie.poster_url);
    poster.alt = `Постер: ${title}`;
    poster.onerror = () => { poster.onerror = null; poster.src = noPosterUrl; };
    document.getElementById('movie-title').textContent = title;
    const original = document.getElementById('movie-original-title');
    original.textContent = movie.title_en || '';
    original.hidden = !movie.title_en || movie.title_en === title;
    const status = document.getElementById('movie-status');
    const reviewRequired = needsReview(movie);
    status.textContent = reviewRequired ? 'Потребує перевірки' : '';
    status.hidden = !reviewRequired;
    status.classList.toggle('needs-review', reviewRequired);
    const quickConfirm = document.getElementById('movie-quick-confirm');
    const canQuickConfirm = movie.tmdb_id > 0 && movie.needs_review;
    quickConfirm.hidden = !canQuickConfirm;
    if (canQuickConfirm) {
        quickConfirm.disabled = confirmingReviewFilenames.has(movie.filename);
        quickConfirm.title = 'Підтвердити поточний запис TMDB без повторного пошуку';
        quickConfirm.onclick = () => confirmMovieIdentity(movie, quickConfirm);
    }
    const facts = document.getElementById('movie-facts');
    facts.replaceChildren();
    const items = [
        {text: movie.media_type === 'tv' ? 'TV' : movie.media_type === 'movie' ? 'Фільм' : 'Тип невідомий', kind: 'type'},
        {text: movie.year || 'Рік невідомий', kind: 'year', clickable: !!movie.year},
    ];
    const tmdbURL = candidateTMDBURL(movie);
    if (movie.vote_count > 0 || tmdbURL) {
        items.push({text: movie.vote_count > 0 ? `★ ${Number(movie.vote_average).toFixed(1)} TMDB ↗` : 'TMDB ↗', kind: 'rating', url: tmdbURL});
    }
    for (const genre of metadataValues(movie.genres)) items.push({text: genre, kind: 'genres', clickable: true});
    for (const item of items) {
        const chip = item.clickable ? metadataButton(item.text, `movie-fact-${item.kind}`) : document.createElement(item.url ? 'a' : 'span');
        if (!item.clickable) chip.className = `movie-fact-${item.kind}`;
        chip.textContent = item.text;
        if (item.url) {
            chip.href = item.url;
            chip.title = 'Відкрити в TMDB';
            chip.setAttribute('aria-label', `${item.text.replace(' ↗', '')}. Відкрити в TMDB`);
            chip.onclick = event => { event.preventDefault(); OpenURL(item.url); };
        }
        facts.appendChild(chip);
    }
    document.querySelector('.movie-section h2').textContent = movie.media_type === 'tv' ? 'Про серіал' : 'Про фільм';
    document.getElementById('movie-plot').textContent = movie.plot || 'Опис поки що відсутній.';
    const cast = document.getElementById('movie-cast-section');
    document.getElementById('movie-cast').replaceChildren(...metadataValues(movie.cast).map(actor => metadataButton(actor, 'movie-cast-link')));
    cast.hidden = !movie.cast;
    document.getElementById('movie-file-path').textContent = movie.file_path || movie.filename;
}

function showMovieView(movie, returnTab = 'library') {
    activeMovieFilename = movie.filename;
    movieReturnTab = returnTab;
    renderMovieView(movie);
    const backLabel = returnTab === 'editor' ? 'Повернутися до редактора' : 'Повернутися до бібліотеки';
    document.getElementById('movie-back').setAttribute('aria-label', backLabel);
    document.getElementById('movie-back').title = backLabel;
    switchTab('movie', 'Перегляд');
    document.getElementById(returnTab === 'editor' ? 'btn-editor' : 'btn-library').classList.add('active');
}

document.getElementById('movie-back').onclick = () => switchTab(movieReturnTab, movieReturnTab === 'editor' ? 'Редактор' : 'Бібліотека');
function refreshRepairViews() {
    const current = allMovies.find(item => item.filename === activeMovieFilename);
    if (current) renderMovieView(current);
    if (document.getElementById('editor-inspector').classList.contains('open')) renderEditorInspector();
}

async function repairMovieMetadata(filename) {
    if (repairingFilename) return;
    const movie = allMovies.find(item => item.filename === filename);
    if (!movie) return;
    repairingFilename = filename;
    metadataRepairFeedback.set(filename, 'Оновлюємо метадані…');
    refreshRepairViews();
    try {
        const result = await RepairMetadata(filename);
        const repaired = applyMetadataRepair(allMovies, movie, result.movie);
        if (repaired === allMovies) {
            metadataRepairFeedback.delete(filename);
            return;
        }
        allMovies = repaired;
        metadataRepairFeedback.set(filename, result.warning ? `Метадані оновлено частково. ${result.warning}` : 'Метадані оновлено.');
        renderLibrary();
        renderFilteredMovies(true);
    } catch (error) {
        metadataRepairFeedback.set(filename, `Не вдалося оновити метадані: ${error}`);
    } finally {
        repairingFilename = '';
        refreshRepairViews();
    }
}
document.getElementById('movie-edit').onclick = () => {
    editorFilter = 'all';
    setEditorActiveFilename(activeMovieFilename);
    document.getElementById('search-input').value = activeMovieFilename;
    switchTab('editor', 'Редактор');
    renderFilteredMovies();
    document.getElementById('editor-inspector').classList.add('open');
    document.querySelector('.editor-workspace').classList.add('has-selection');
    requestAnimationFrame(() => document.querySelector('.movie-row')?.scrollIntoView({block: 'center'}));
};

function renderLibrary() {
    const grid = document.getElementById('library-grid');
    const query = document.getElementById('library-search').value.trim().toLocaleLowerCase('uk-UA');
    const movies = allMovies.filter(movie => {
        const matchesType = libraryFilter === 'all' || (libraryFilter === 'no-poster' ? !movie.poster_url : movie.media_type === libraryFilter);
        return matchesType && matchesCollectionSearch(movie, query);
    });
    const sort = document.getElementById('library-sort').value;
    if (sort === 'title') movies.sort((a, b) => (a.title_ua || a.title_en || a.file_label || '').localeCompare(b.title_ua || b.title_en || b.file_label || '', 'uk'));
    if (sort === 'year') movies.sort((a, b) => Number(b.year || 0) - Number(a.year || 0));
    if (sort === 'rating') movies.sort((a, b) => Number(b.vote_average || 0) - Number(a.vote_average || 0));
    grid.replaceChildren();
    if (movies.length === 0) {
        const empty = document.createElement('div');
        empty.className = 'library-empty';
        empty.textContent = allMovies.length ? 'За цим запитом нічого не знайдено.' : 'Бібліотека порожня. Натисніть «Сканувати», щоб додати файли.';
        grid.appendChild(empty);
        updateLibraryScrolledState();
        return;
    }
    for (const movie of movies) {
        const card = document.createElement('article');
        card.className = 'library-movie';
        card.title = `${movie.file_label || movie.filename} — переглянути`;
        const open = document.createElement('button');
        open.type = 'button';
        open.className = 'library-open';
        open.setAttribute('aria-label', `Переглянути: ${movie.title_ua || movie.title_en || movie.file_label || movie.filename}`);
        const poster = document.createElement('img');
        poster.src = safePosterURL(movie.poster_url);
        poster.alt = '';
        poster.loading = 'lazy';
        poster.onerror = () => { poster.onerror = null; poster.src = noPosterUrl; };
        const art = document.createElement('div');
        art.className = 'library-poster';
        art.appendChild(poster);
        if (needsReview(movie)) {
            const badge = document.createElement('span');
            badge.className = 'library-review-badge';
            badge.textContent = 'Перевірити';
            art.appendChild(badge);
            if (movie.tmdb_id > 0 && movie.needs_review) {
                const confirm = document.createElement('button');
                confirm.type = 'button';
                confirm.className = 'library-confirm';
                confirm.textContent = 'Підтвердити';
                const cardTitle = movie.title_ua || movie.title_en || movie.file_label || movie.filename;
                confirm.title = 'Підтвердити поточний запис TMDB без повторного пошуку';
                confirm.setAttribute('aria-label', `Підтвердити запис: ${cardTitle}`);
                confirm.onclick = event => {
                    event.stopPropagation();
                    confirmMovieIdentity(movie, confirm);
                };
                card.appendChild(confirm);
            }
        }
        const title = document.createElement('strong');
        title.textContent = movie.title_ua || movie.title_en || movie.file_label || 'Невідомий запис';
        const meta = movie.year ? metadataButton(movie.year, 'library-movie-meta') : document.createElement('span');
        if (!movie.year) meta.className = 'library-movie-meta';
        meta.textContent = movie.year || 'Рік невідомий';
        const metaRow = document.createElement('div');
        metaRow.className = 'library-movie-meta-row';
        metaRow.appendChild(meta);
        if (movie.media_type === 'tv') {
            const tvBadge = document.createElement('span');
            tvBadge.className = 'library-tv-badge';
            tvBadge.textContent = 'TV';
            metaRow.appendChild(tvBadge);
        }
        if (movie.vote_count > 0) {
            const rating = document.createElement('span');
            rating.className = 'library-rating';
            rating.textContent = `★ ${Number(movie.vote_average).toFixed(1)}`;
            metaRow.appendChild(rating);
        }
        const genres = document.createElement('span');
        genres.className = 'library-movie-genres';
        const genreValues = metadataValues(movie.genres);
        if (!genreValues.length) genres.textContent = 'Жанр не вказано';
        genreValues.forEach((genre, index) => {
            if (index) genres.append(document.createTextNode(', '));
            genres.append(metadataButton(genre, 'library-genre-link'));
        });
        if (movie.genres) genres.title = movie.genres;
        open.append(art, title);
        card.append(open, metaRow, genres);
        card.onclick = () => showMovieView(movie);
        grid.appendChild(card);
    }
    updateLibraryScrolledState();
}

function updateLibraryScrolledState() {
    document.getElementById('panel-library').classList.toggle('library-scrolled', document.getElementById('library-grid').scrollTop > 8);
}

document.getElementById('library-search').addEventListener('input', renderLibrary);
document.getElementById('library-grid').addEventListener('scroll', updateLibraryScrolledState, {passive: true});
document.getElementById('library-sort').addEventListener('change', renderLibrary);
document.querySelector('.library-filters').addEventListener('click', event => {
    const chip = event.target.closest('.filter-chip');
    if (!chip) return;
    libraryFilter = chip.dataset.filter;
    document.querySelectorAll('.filter-chip').forEach(button => button.classList.toggle('active', button === chip));
    renderLibrary();
});
let hintsCache = {};
let mediaTypesCache = {};
let checkedCache = new Set();
let editorFilter = 'all';
let editorActiveFilename = '';
let visibleEditorMovies = [];
let editorVariants = null;
let updateEditorVariants = null;
let editorPreview = null;

async function loadMovies(focusFilename = '') {
    const list = document.getElementById('movie-list');
    list.textContent = 'Завантаження…';
    try {
        allMovies = await GetMovies();
		checkedCache = new Set([...checkedCache].filter(filename => allMovies.some(movie => movie.filename === filename)));
		if (document.getElementById('panel-movie').classList.contains('active')) {
			const current = allMovies.find(movie => movie.filename === activeMovieFilename);
			if (current) renderMovieView(current);
		}
		document.getElementById('library-movies').textContent = allMovies.filter(movie => movie.media_type === 'movie').length.toLocaleString('uk-UA');
		document.getElementById('library-series').textContent = allMovies.filter(movie => movie.media_type === 'tv').length.toLocaleString('uk-UA');
		renderLibrary();
		renderFilteredMovies(true);
		if (editorActiveFilename) renderEditorInspector();
		if (focusFilename && focusFilename === editorActiveFilename) {
			requestAnimationFrame(() => {
				const row = Array.from(document.querySelectorAll('.movie-row')).find(item => item.dataset.filename === focusFilename);
				if (row) { row.scrollIntoView({block: 'center'}); row.classList.add('movie-row-focused'); setTimeout(() => row.classList.remove('movie-row-focused'), 1600); }
			});
		}
    } catch (e) { console.error(e); }
}

function editorStatus(movie) {
    if (!movie.tmdb_id) return {icon: '!', label: 'Не розпізнано', kind: 'unresolved'};
    if (movie.needs_review) return {icon: '!', label: `Потребує перевірки: ${reviewReasonLabel(movie.review_reason)}`, kind: 'review'};
    return {icon: '✓', label: 'Розпізнано', kind: 'recognized'};
}

function editorElement(tag, className, textValue) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (textValue !== undefined) element.textContent = textValue;
    return element;
}

function hideEditorPreview() {
    editorPreview?.remove();
    editorPreview = null;
}

function showEditorPreview(anchor, movie) {
    hideEditorPreview();
    if (!movie.tmdb_id) return;
    const preview = editorElement('div', 'editor-hover-preview');
    preview.setAttribute('role', 'tooltip');
    const poster = editorElement('img', 'editor-hover-poster');
    poster.src = safePosterURL(movie.poster_url);
    poster.alt = '';
    poster.onerror = () => { poster.onerror = null; poster.src = noPosterUrl; };
    const body = editorElement('div', 'editor-hover-body');
    body.appendChild(editorElement('strong', '', movie.title_ua || movie.title_en || 'Без назви'));
    body.appendChild(editorElement('span', '', `${movie.year || 'Рік невідомий'} · ${mediaTypeLabel(movie.media_type)}${movie.vote_count > 0 ? ` · ★ ${Number(movie.vote_average).toFixed(1)}` : ''}`));
    if (movie.plot) body.appendChild(editorElement('p', '', movie.plot));
    preview.append(poster, body);
    document.body.appendChild(preview);
    editorPreview = preview;
    const rect = anchor.getBoundingClientRect();
    const left = rect.left >= preview.offsetWidth + 18 ? rect.left - preview.offsetWidth - 10 : rect.right + 10;
    preview.style.left = `${Math.max(8, Math.min(left, window.innerWidth - preview.offsetWidth - 8))}px`;
    preview.style.top = `${Math.max(8, Math.min(rect.top - 12, window.innerHeight - preview.offsetHeight - 8))}px`;
}

function updateEditorSelection() {
    const count = checkedCache.size;
    const bar = document.getElementById('editor-bulk');
    bar.hidden = count === 0;
    document.getElementById('editor-selected-count').textContent = `Вибрано: ${count}`;
    const selectAll = document.getElementById('editor-select-all');
    const visibleCount = visibleEditorMovies.filter(movie => checkedCache.has(movie.filename)).length;
    selectAll.checked = visibleEditorMovies.length > 0 && visibleCount === visibleEditorMovies.length;
    selectAll.indeterminate = visibleCount > 0 && visibleCount < visibleEditorMovies.length;
    selectAll.disabled = visibleEditorMovies.length === 0;
    if (count === 0) closeEditorBatchPanel();
    else if (!document.getElementById('editor-batch-panel').hidden) renderEditorBatchPanel();
}

function closeEditorBatchPanel() {
    const panel = document.getElementById('editor-batch-panel');
    const wasOpen = !panel.hidden;
    panel.hidden = true;
    if (wasOpen && editorActiveFilename && document.getElementById('editor-inspector').classList.contains('open')) renderEditorInspector();
}

function renderEditorBatchPanel() {
    const list = document.getElementById('editor-batch-list');
    const selected = [...checkedCache].map(filename => allMovies.find(movie => movie.filename === filename)).filter(Boolean);
    list.replaceChildren();
    document.getElementById('editor-batch-count').textContent = `Вибрано: ${selected.length}`;
    for (const movie of selected) {
        const row = editorElement('div', 'editor-batch-row');
        const identity = editorElement('div', 'editor-batch-identity');
        identity.appendChild(editorElement('strong', '', movie.title_ua || movie.title_en || 'Не розпізнано'));
        const filename = editorElement('span', '', movie.file_label || movie.filename);
        filename.title = movie.file_path || movie.filename;
        identity.appendChild(filename);
        const typeLabel = editorElement('label', '', 'Тип');
        const type = editorElement('select', 'editor-batch-type');
        for (const [value, label] of [['auto', 'Авто'], ['movie', 'Фільм'], ['tv', 'Серіал']]) {
            const option = editorElement('option', '', label); option.value = value; type.appendChild(option);
        }
        type.value = mediaTypesCache[movie.filename] || 'auto';
        type.onchange = () => cacheEditorValue(mediaTypesCache, movie.filename, type.value);
        typeLabel.appendChild(type);
        const hintLabel = editorElement('label', '', 'Підказка');
        const hint = editorElement('input', 'editor-batch-hint');
        hint.type = 'text'; hint.placeholder = 'Назва або IMDb ID'; hint.value = hintsCache[movie.filename] || '';
        hint.oninput = () => cacheEditorValue(hintsCache, movie.filename, hint.value);
        hintLabel.appendChild(hint);
        row.append(identity, typeLabel, hintLabel);
        list.appendChild(row);
    }
}

document.getElementById('editor-batch-open').onclick = () => {
    if (!checkedCache.size) return;
    renderEditorBatchPanel();
    document.getElementById('editor-batch-panel').hidden = false;
    document.getElementById('editor-batch-close').focus();
};
document.getElementById('editor-batch-close').onclick = closeEditorBatchPanel;
document.getElementById('editor-batch-panel').addEventListener('click', event => {
    if (event.target.id === 'editor-batch-panel') closeEditorBatchPanel();
});
document.getElementById('editor-batch-apply-type').onclick = () => {
    const value = document.getElementById('editor-batch-type').value;
    if (!value) return;
    for (const filename of checkedCache) cacheEditorValue(mediaTypesCache, filename, value);
    renderEditorBatchPanel();
};
document.getElementById('editor-batch-fix').onclick = () => runEditorFix(checkedCache);
document.addEventListener('keydown', event => {
    const batchPanel = document.getElementById('editor-batch-panel');
    if (event.key === 'Escape' && !batchPanel.hidden) {
        event.preventDefault(); closeEditorBatchPanel(); document.getElementById('editor-batch-open').focus();
        return;
    }
    const panelActive = document.getElementById('panel-editor').classList.contains('active');
    const dialogOpen = Boolean(document.getElementById('about-dialog')?.open);
    if (!shouldHandleEditorArrowKey(event, { panelActive, batchOpen: !batchPanel.hidden, dialogOpen })) return;
    const delta = event.key === 'ArrowDown' ? 1 : -1;
    const nextFilename = adjacentEditorFilename(visibleEditorMovies, editorActiveFilename, delta);
    if (!nextFilename) return;
    event.preventDefault();
    selectEditorMovie(nextFilename, { scrollIntoView: true });
});

function renderMovies(movies) {
    const list = document.getElementById('movie-list');
    hideEditorPreview();
    list.replaceChildren();
    if (!movies.length) {
        const isReviewEmpty = editorFilter !== 'all' && !document.getElementById('search-input').value.trim();
        const message = !allMovies.length ? 'Колекція порожня. Запустіть сканування.' : isReviewEmpty ? 'Всі файли розпізнані' : 'Нічого не знайдено.';
        list.appendChild(editorElement('div', 'editor-empty', message));
    }
    for (const movie of movies) {
        const row = editorElement('div', 'movie-row');
        row.dataset.filename = movie.filename;
        row.tabIndex = 0;
        row.setAttribute('role', 'button');
        row.setAttribute('aria-label', `Редагувати ${movie.title_ua || movie.title_en || movie.file_label || movie.filename}`);
        row.classList.toggle('active', movie.filename === editorActiveFilename);

        const checkCell = editorElement('div', 'col-cb');
        const checkbox = editorElement('input', 'row-cb');
        checkbox.type = 'checkbox';
        checkbox.checked = checkedCache.has(movie.filename);
        checkbox.setAttribute('aria-label', `Вибрати ${movie.file_label || movie.filename}`);
        checkbox.addEventListener('click', event => event.stopPropagation());
        checkbox.addEventListener('change', () => {
            checkedCache = changeEditorSelection(checkedCache, [movie.filename], checkbox.checked);
            updateEditorSelection();
        });
        checkCell.appendChild(checkbox);

        const titleCell = editorElement('div', 'col-file');
        titleCell.appendChild(editorElement('strong', 'editor-row-title', movie.title_ua || movie.title_en || 'Не розпізнано'));
        const file = editorElement('span', 'editor-row-file', movie.file_label || movie.filename);
        file.title = movie.file_path || movie.filename;
        titleCell.appendChild(file);
        const yearCell = editorElement('span', 'col-year', movie.year || '—');
        const typeCell = editorElement('span', 'col-type', movie.media_type === 'tv' ? 'Серіал' : movie.media_type === 'movie' ? 'Фільм' : '—');
        const ratingCell = editorElement('span', 'col-rating', movie.vote_count > 0 ? `★ ${Number(movie.vote_average).toFixed(1)}` : '—');
        const status = editorStatus(movie);
        const statusCell = editorElement('span', `col-status status-${status.kind}`, status.icon);
        statusCell.title = status.label;
        statusCell.setAttribute('aria-label', status.label);
        const actionCell = editorElement('div', 'col-action');
        const rowAction = editorRowActionKind(movie);
        if (rowAction === 'confirm') {
            const quickConfirm = editorElement('button', 'editor-icon-button editor-row-confirm');
            const check = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
            check.setAttribute('viewBox', '0 0 24 24');
            check.setAttribute('width', '16'); check.setAttribute('height', '16'); check.setAttribute('aria-hidden', 'true');
            const checkPath = document.createElementNS('http://www.w3.org/2000/svg', 'path');
            checkPath.setAttribute('d', 'M5 13l4 4L19 7');
            checkPath.setAttribute('fill', 'none'); checkPath.setAttribute('stroke', 'currentColor'); checkPath.setAttribute('stroke-width', '2.2');
            checkPath.setAttribute('stroke-linecap', 'round'); checkPath.setAttribute('stroke-linejoin', 'round');
            check.appendChild(checkPath); quickConfirm.appendChild(check);
            quickConfirm.type = 'button';
            quickConfirm.title = 'Підтвердити поточний запис TMDB';
            quickConfirm.setAttribute('aria-label', `Підтвердити запис: ${movie.title_ua || movie.title_en || movie.file_label || movie.filename}`);
            quickConfirm.disabled = confirmingReviewFilenames.has(movie.filename) || repairingFilename === movie.filename;
            quickConfirm.onclick = event => {
                event.stopPropagation();
                hideEditorPreview();
                confirmMovieIdentity(movie, quickConfirm);
            };
            actionCell.appendChild(quickConfirm);
        } else if (rowAction === 'variants') {
            const quickVariants = editorElement('button', 'editor-icon-button editor-row-variants');
            const searchIcon = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
            searchIcon.setAttribute('viewBox', '0 0 24 24');
            searchIcon.setAttribute('width', '15'); searchIcon.setAttribute('height', '15'); searchIcon.setAttribute('aria-hidden', 'true');
            const circle = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
            circle.setAttribute('cx', '11'); circle.setAttribute('cy', '11'); circle.setAttribute('r', '7');
            circle.setAttribute('fill', 'none'); circle.setAttribute('stroke', 'currentColor'); circle.setAttribute('stroke-width', '2');
            const handle = document.createElementNS('http://www.w3.org/2000/svg', 'path');
            handle.setAttribute('d', 'm20 20-3.5-3.5');
            handle.setAttribute('fill', 'none'); handle.setAttribute('stroke', 'currentColor'); handle.setAttribute('stroke-width', '2');
            handle.setAttribute('stroke-linecap', 'round');
            searchIcon.append(circle, handle); quickVariants.appendChild(searchIcon);
            quickVariants.type = 'button';
            quickVariants.title = 'Знайти варіанти в TMDB';
            quickVariants.setAttribute('aria-label', `Знайти варіанти: ${movie.file_label || movie.filename}`);
            quickVariants.disabled = !!repairingFilename;
            quickVariants.onclick = event => {
                event.stopPropagation();
                hideEditorPreview();
                selectEditorMovie(movie.filename);
                if (editorVariants?.busy) return;
                searchEditorVariants(movie.filename);
            };
            actionCell.appendChild(quickVariants);
        }
        const view = editorElement('button', 'editor-icon-button');
        const eye = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
        eye.setAttribute('viewBox', '0 0 24 24');
        eye.setAttribute('width', '17'); eye.setAttribute('height', '17'); eye.setAttribute('aria-hidden', 'true');
        const eyeShape = document.createElementNS('http://www.w3.org/2000/svg', 'path');
        eyeShape.setAttribute('d', 'M2 12s3.6-6 10-6 10 6 10 6-3.6 6-10 6S2 12 2 12Z M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6Z');
        eyeShape.setAttribute('fill', 'none'); eyeShape.setAttribute('stroke', 'currentColor'); eyeShape.setAttribute('stroke-width', '1.8');
        eye.appendChild(eyeShape); view.appendChild(eye);
        view.type = 'button';
        view.title = movie.tmdb_id ? '' : 'Переглянути картку';
        view.setAttribute('aria-label', `Переглянути картку: ${movie.title_ua || movie.title_en || movie.filename}`);
        view.onmouseenter = () => showEditorPreview(view, movie);
        view.onmouseleave = hideEditorPreview;
        view.onfocus = () => showEditorPreview(view, movie);
        view.onblur = hideEditorPreview;
        view.onclick = event => { event.stopPropagation(); hideEditorPreview(); showMovieView(movie, 'editor'); };
        actionCell.appendChild(view);
        row.append(checkCell, titleCell, yearCell, typeCell, ratingCell, statusCell, actionCell);
        row.onclick = () => selectEditorMovie(movie.filename);
        row.onkeydown = event => {
            if ((event.key === 'Enter' || event.key === ' ') && event.target === row) { event.preventDefault(); selectEditorMovie(movie.filename); }
        };
        list.appendChild(row);
    }
    updateEditorSelection();
    if (document.getElementById('editor-inspector-content').dataset.filename !== editorActiveFilename) renderEditorInspector();
}

function selectEditorMovie(filename, { scrollIntoView = false } = {}) {
    if (editorActiveFilename === filename && document.getElementById('editor-inspector').classList.contains('open')) {
        if (scrollIntoView) scrollActiveEditorRowIntoView();
        return;
    }
    setEditorActiveFilename(filename);
    document.querySelectorAll('#movie-list .movie-row').forEach(row => row.classList.toggle('active', row.dataset.filename === filename));
    renderEditorInspector();
    document.getElementById('editor-inspector').classList.add('open');
    document.querySelector('.editor-workspace').classList.add('has-selection');
    if (scrollIntoView) scrollActiveEditorRowIntoView();
}

function closeEditorInspector() {
    inspectorMetadataPopover.hide();
    clearEditorConfirmFeedback();
    setEditorActiveFilename('');
    document.getElementById('editor-inspector').classList.remove('open');
    document.querySelector('.editor-workspace').classList.remove('has-selection');
    document.querySelectorAll('#movie-list .movie-row').forEach(row => row.classList.remove('active'));
    renderEditorInspector();
}

function setEditorActiveFilename(filename) {
    if (editorActiveFilename !== filename) {
        editorVariants = null;
        updateEditorVariants = null;
    }
    editorActiveFilename = filename;
}

function renderEditorInspector() {
    inspectorMetadataPopover.hide();
    const content = document.getElementById('editor-inspector-content');
    content.replaceChildren();
    content.dataset.filename = editorActiveFilename;
    const movie = allMovies.find(item => item.filename === editorActiveFilename);
    if (!movie) {
        content.appendChild(editorElement('div', 'editor-inspector-empty', 'Виберіть запис у списку, щоб переглянути й змінити його.'));
        return;
    }
    const close = editorElement('button', 'editor-inspector-close', '✕');
    close.type = 'button'; close.title = 'Закрити панель'; close.setAttribute('aria-label', 'Закрити панель');
    close.onclick = closeEditorInspector;
    content.appendChild(close);
    const hero = editorElement('div', 'inspector-hero');
    const poster = editorElement('img', 'inspector-hero-poster');
    poster.src = safePosterURL(movie.poster_url);
    poster.alt = `Постер: ${movie.title_ua || movie.title_en || 'Без назви'}`;
    poster.onerror = () => { poster.onerror = null; poster.src = noPosterUrl; };
    const heroDetails = editorElement('div', 'inspector-hero-details');
    const title = editorElement('h2', 'inspector-title');
    const titleLink = editorElement('button', 'inspector-title-link', movie.title_ua || movie.title_en || 'Не розпізнано');
    titleLink.type = 'button';
    titleLink.title = 'Переглянути картку';
    titleLink.setAttribute('aria-label', `Переглянути картку: ${titleLink.textContent}`);
    titleLink.onclick = () => showMovieView(movie, 'editor');
    title.appendChild(titleLink);
    heroDetails.appendChild(title);
    if (movie.title_en && movie.title_en !== movie.title_ua) heroDetails.appendChild(editorElement('p', 'inspector-original', movie.title_en));
    const status = editorStatus(movie);
    const meta = editorElement('div', 'inspector-meta');
    meta.appendChild(editorElement('span', `inspector-status status-${status.kind}`, `${status.icon} ${status.label}`));
    if (movie.tmdb_id > 0 && movie.needs_review) {
        const confirmButton = editorElement('button', 'inspector-confirm', '✓ Підтвердити');
        confirmButton.type = 'button';
        confirmButton.title = 'Підтвердити поточний запис TMDB без повторного пошуку';
        confirmButton.setAttribute('aria-label', `Підтвердити запис: ${movie.title_ua || movie.title_en || movie.file_label || movie.filename}`);
        confirmButton.disabled = !!repairingFilename || confirmingReviewFilenames.has(movie.filename);
        confirmButton.onclick = () => confirmMovieIdentity(movie, confirmButton);
        meta.appendChild(confirmButton);
    }
    meta.appendChild(editorElement('span', '', movie.year || 'Рік невідомий'));
    if (movie.media_type === 'tv') meta.appendChild(editorElement('span', '', 'TV'));
    const tmdbURL = candidateTMDBURL(movie);
    const tmdbTools = editorElement('div', 'inspector-tmdb-tools');
    if (movie.vote_count > 0 || tmdbURL) {
        const ratingText = movie.vote_count > 0 ? `★ ${Number(movie.vote_average).toFixed(1)} TMDB ↗` : 'TMDB ↗';
        const rating = editorElement(tmdbURL ? 'a' : 'span', 'inspector-rating', ratingText);
        if (tmdbURL) {
            rating.href = tmdbURL;
            rating.title = 'Відкрити в TMDB';
            rating.setAttribute('aria-label', `${ratingText.replace(' ↗', '')}. Відкрити в TMDB`);
            rating.onclick = event => { event.preventDefault(); OpenURL(tmdbURL); };
        }
        tmdbTools.appendChild(rating);
    }
    const repairButton = editorElement('button', 'inspector-repair-icon');
    repairButton.type = 'button';
    const repairBusy = repairingFilename === movie.filename;
    repairButton.disabled = !!repairingFilename || !(movie.tmdb_id > 0 && ['movie', 'tv'].includes(movie.media_type));
    repairButton.title = repairBusy ? 'Оновлення метаданих…' : movie.tmdb_id > 0 ? 'Оновити метадані' : 'Спочатку оберіть запис TMDB';
    repairButton.setAttribute('aria-label', 'Оновити метадані');
    repairButton.setAttribute('aria-busy', String(repairBusy));
    const bolt = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    bolt.setAttribute('viewBox', '0 0 24 24');
    bolt.setAttribute('aria-hidden', 'true');
    const boltPath = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    boltPath.setAttribute('d', 'M13 2 4 14h7l-1 8L20 9h-7V2Z');
    bolt.append(boltPath);
    repairButton.append(bolt);
    repairButton.onclick = () => repairMovieMetadata(movie.filename);
    tmdbTools.append(repairButton);
    meta.append(tmdbTools);
    heroDetails.appendChild(meta);
    const metadataControls = editorElement('div', 'inspector-metadata-controls');
    for (const [label, value, empty] of [['Опис', movie.plot, 'Опис відсутній.'], ['Актори', movie.cast, 'Актори не вказані.']]) {
        const trigger = editorElement('button', 'inspector-metadata-trigger', label);
        trigger.type = 'button';
        inspectorMetadataPopover.attach(trigger, label, value || empty);
        metadataControls.append(trigger);
    }
    heroDetails.append(metadataControls);
    hero.append(poster, heroDetails);
    content.appendChild(hero);
    const path = editorElement('div', 'inspector-file');
    path.appendChild(editorElement('span', 'inspector-label', 'ФАЙЛ'));
    path.appendChild(editorElement('strong', '', movie.file_path || movie.filename));
    content.appendChild(path);
    const fields = editorElement('div', 'inspector-fields');
    const typeLabel = editorElement('label', '', 'Тип для пошуку');
    const type = editorElement('select', 'media-type-select');
    for (const [value, label] of [['auto', 'Авто'], ['movie', 'Фільм'], ['tv', 'Серіал']]) {
        const option = editorElement('option', '', label); option.value = value; type.appendChild(option);
    }
    type.value = mediaTypesCache[movie.filename] || 'auto';
    type.onchange = () => {
        cacheEditorValue(mediaTypesCache, movie.filename, type.value);
        clearEditorVariants(movie.filename);
    };
    typeLabel.appendChild(type);
    const hintLabel = editorElement('label', '', 'Назва, рік або підказка');
    const hint = editorElement('input', 'hint-input');
    hint.type = 'text'; hint.placeholder = 'Назва, рік або підказка (наприклад: Жінки, 2008 або 2008)'; hint.value = hintsCache[movie.filename] || '';
    hint.oninput = () => {
        cacheEditorValue(hintsCache, movie.filename, hint.value);
        clearEditorVariants(movie.filename);
    };
    hint.onkeydown = event => {
        if (event.key === 'Enter') {
            event.preventDefault();
            searchEditorVariants(movie.filename);
        }
    };
    hintLabel.appendChild(hint);
    fields.append(typeLabel, hintLabel);
    content.appendChild(fields);
    const actions = editorElement('div', 'inspector-actions');
    const candidatesButton = editorElement('button', 'primary-button', 'Знайти варіанти');
    candidatesButton.type = 'button';
    candidatesButton.disabled = !!repairingFilename;
    const remove = editorElement('button', 'inspector-delete', 'Видалити');
    remove.type = 'button';
    remove.title = 'Видалити запис із MovieList';
    remove.setAttribute('aria-controls', 'inspector-delete-confirm');
    remove.setAttribute('aria-expanded', 'false');
    actions.append(candidatesButton, remove);
    content.appendChild(actions);
    const repairFeedback = editorElement('p', 'inspector-repair-feedback', metadataRepairFeedback.get(movie.filename) || '');
    repairFeedback.setAttribute('role', 'status');
    repairFeedback.setAttribute('aria-live', 'polite');
    repairFeedback.hidden = !repairFeedback.textContent;
    content.append(repairFeedback);
    const deletePanel = editorElement('section', 'inspector-delete-confirm');
    deletePanel.id = 'inspector-delete-confirm';
    deletePanel.hidden = true;
    deletePanel.setAttribute('aria-label', 'Підтвердження видалення');
    const deleteError = editorElement('p', 'inspector-delete-error');
    deleteError.setAttribute('role', 'alert');
    deleteError.hidden = true;
    const deleteActions = editorElement('div', 'inspector-delete-actions');
    const cancelDelete = editorElement('button', '', 'Скасувати');
    cancelDelete.type = 'button';
    const confirmDelete = editorElement('button', 'inspector-delete-confirm-button', 'Видалити запис');
    confirmDelete.type = 'button';
    deleteActions.append(cancelDelete, confirmDelete);
    deletePanel.appendChild(deleteActions);
    content.append(deletePanel, deleteError);
    let deleting = false;
    const hideDeletePanel = () => {
        if (deleting) return;
        deletePanel.hidden = true;
        deleteError.hidden = true;
        remove.setAttribute('aria-expanded', 'false');
        remove.focus();
    };
    remove.onclick = () => {
        if (deleting) return;
        if (!deletePanel.hidden) {
            hideDeletePanel();
            return;
        }
        deleteError.hidden = true;
        deletePanel.hidden = false;
        remove.setAttribute('aria-expanded', 'true');
        cancelDelete.focus();
    };
    cancelDelete.onclick = hideDeletePanel;
    deletePanel.addEventListener('keydown', event => {
        if (event.key === 'Escape' && !deleting) {
            event.preventDefault();
            hideDeletePanel();
        }
    });
    confirmDelete.onclick = async () => {
        if (deleting) return;
        deleting = true;
        confirmDelete.disabled = true;
        cancelDelete.disabled = true;
        deleteError.hidden = true;
        try {
            await DeleteMovie(movie.filename);
        } catch (error) {
            deleteError.textContent = `Не вдалося видалити запис: ${error}`;
            deleteError.hidden = false;
            deleting = false;
            confirmDelete.disabled = false;
            cancelDelete.disabled = false;
            return;
        }
        checkedCache.delete(movie.filename);
        if (editorActiveFilename === movie.filename) closeEditorInspector();
        await loadMovies();
        await loadStats();
    };
    const candidatesPanel = editorElement('div', 'inspector-candidates');
    content.appendChild(candidatesPanel);
    mountEditorVariants(movie.filename, candidatesButton, candidatesPanel);
}

function clearEditorVariants(filename) {
    if (filename !== editorActiveFilename) return;
    editorVariants = null;
    updateEditorVariants?.();
}

function mountEditorVariants(filename, button, panel) {
    updateEditorVariants = () => {
        const operation = editorVariants;
        const busy = operation?.busy === true;
        button.disabled = busy || !!repairingFilename;
        button.setAttribute('aria-busy', String(busy));
        panel.replaceChildren();
        if (!operation) {
            return;
        }
        const close = editorElement('button', 'inspector-secondary', 'Закрити варіанти');
        close.type = 'button';
        close.onclick = () => {
            clearEditorVariants(filename);
            button.focus();
        };
        panel.appendChild(close);
        const status = candidateStatus(operation.candidates, operation.error);
        if (busy || status.text) {
            const message = editorElement('p', '', busy ? 'Пошук варіантів…' : status.text);
            message.setAttribute('role', status.kind === 'error' ? 'alert' : 'status');
            panel.appendChild(message);
        }
        for (const candidate of (operation.candidates || []).slice(0, 5)) {
            panel.appendChild(renderEditorCandidate(filename, candidate));
        }
        if (operation.warning) panel.appendChild(editorElement('p', '', 'Пошук TMDB завершено частково.'));
    };
    updateEditorVariants();
    button.onclick = () => searchEditorVariants(filename);
}

async function searchEditorVariants(filename) {
    if (filename !== editorActiveFilename) return;
    const operation = {busy: true};
    editorVariants = operation;
    updateEditorVariants?.();
    try {
        const {candidates, warning} = await SearchTMDBVariants(candidateSearchPayload(filename, hintsCache, mediaTypesCache));
        Object.assign(operation, {candidates, warning});
    } catch (error) {
        operation.error = error;
    } finally {
        if (editorVariants === operation && editorActiveFilename === filename) {
            operation.busy = false;
            updateEditorVariants?.();
        }
    }
}

function renderEditorCandidate(filename, candidate) {
    const item = editorElement('div', 'candidate-item');
    const label = editorElement('div', 'candidate-label');
    label.appendChild(editorElement('strong', '', candidate.title || candidate.original_title || 'Без назви'));
    label.appendChild(editorElement('span', '', `${candidate.original_title || '—'} · ${candidate.year || '—'} · ${mediaTypeLabel(candidate.media_type)}`));
    const url = candidateTMDBURL(candidate);
    if (url) {
        const tmdb = editorElement('button', 'candidate-tmdb-link', `TMDB ${candidate.tmdb_id} ↗`);
        tmdb.type = 'button'; tmdb.onclick = () => OpenURL(url); label.appendChild(tmdb);
    }
    const buttons = editorElement('div', 'candidate-actions');
    const detailsButton = editorElement('button', 'inspector-secondary', 'Деталі');
    detailsButton.type = 'button';
    const choose = editorElement('button', 'primary-button', 'Обрати');
    choose.type = 'button';
    const detailsPanel = editorElement('div', 'candidate-popover candidate-inline-details');
    detailsPanel.hidden = true;
    detailsButton.onclick = async () => {
        if (detailsButton.dataset.loaded === 'true') { detailsPanel.hidden = !detailsPanel.hidden; return; }
        detailsButton.disabled = true;
        try {
            const details = await GetTMDBCandidateDetails(candidateConfirmPayload(filename, candidate));
            if (editorActiveFilename !== filename || !item.isConnected) return;
            renderCandidatePopover(detailsPanel, details);
            detailsButton.dataset.loaded = 'true'; detailsPanel.hidden = false;
        } catch (error) { detailsPanel.textContent = `Не вдалося завантажити деталі: ${error}`; detailsPanel.hidden = false; }
        finally { detailsButton.disabled = false; }
    };
    choose.onclick = async () => {
        choose.disabled = true; choose.textContent = 'Збереження…';
        try {
            await ConfirmTMDBCandidate(candidateConfirmPayload(filename, candidate));
            clearEditorVariants(filename);
            await loadMovies(filename);
            await loadStats();
        }
        catch (error) { choose.disabled = false; choose.textContent = 'Повторити'; alert(`Не вдалося обрати фільм: ${error}`); }
    };
    buttons.append(detailsButton, choose);
    item.append(label, buttons, detailsPanel);
    return item;
}

function renderFilteredMovies(preserveInspector = false) {
    const query = document.getElementById('search-input').value;
    document.getElementById('search-clear').hidden = query.length === 0;
    const sort = document.getElementById('editor-sort').value;
    visibleEditorMovies = filterAndSortEditorMovies(allMovies, query, editorFilter, sort);
    if (editorActiveFilename && !shouldKeepEditorInspector(editorActiveFilename, allMovies, visibleEditorMovies, preserveInspector === true)) closeEditorInspector();
    document.querySelectorAll('.editor-filter').forEach(button => button.classList.toggle('active', button.dataset.filter === editorFilter));
    document.getElementById('editor-count').textContent = `${visibleEditorMovies.length} із ${allMovies.length}`;
    renderMovies(visibleEditorMovies);
}

document.getElementById('search-input').addEventListener('input', renderFilteredMovies);
document.getElementById('editor-sort').addEventListener('change', renderFilteredMovies);
document.querySelector('.editor-filters').addEventListener('click', event => {
    const button = event.target.closest('.editor-filter');
    if (!button) return;
    editorFilter = button.dataset.filter;
    renderFilteredMovies();
});
document.getElementById('search-clear').addEventListener('click', () => {
    const input = document.getElementById('search-input');
    input.value = ''; renderFilteredMovies(); input.focus();
});
document.getElementById('search-input').addEventListener('keydown', event => {
    if (event.key === 'Escape' && event.currentTarget.value) { event.currentTarget.value = ''; renderFilteredMovies(); }
});
document.getElementById('editor-select-all').addEventListener('change', event => {
    checkedCache = changeEditorSelection(checkedCache, visibleEditorMovies.map(movie => movie.filename), event.target.checked);
    document.querySelectorAll('#movie-list .movie-row').forEach(row => { row.querySelector('.row-cb').checked = checkedCache.has(row.dataset.filename); });
    updateEditorSelection();
});
document.getElementById('editor-clear-selection').onclick = () => {
    checkedCache = new Set();
    document.querySelectorAll('#movie-list .row-cb').forEach(checkbox => { checkbox.checked = false; });
    updateEditorSelection();
};
document.getElementById('movie-list').addEventListener('scroll', hideEditorPreview);
window.addEventListener('resize', hideEditorPreview);

function renderCandidatePopover(popover, details) {
	popover.replaceChildren();
	if (details.poster_url) { const img = document.createElement('img'); img.src = details.poster_url; img.alt = ''; img.className = 'candidate-popover-poster'; popover.appendChild(img); }
	const body = document.createElement('div'); body.className = 'candidate-popover-body';
	const heading = document.createElement('strong'); heading.textContent = details.title || details.original_title || 'Без назви';
	const meta = document.createElement('div'); meta.textContent = `${details.release_date || 'дата невідома'} · ${formatRuntime(details.runtime)}${details.short_film ? ' · Короткометражний' : ''}`;
	const rating = document.createElement('div'); rating.className = 'candidate-rating'; rating.textContent = formatTMDBRating(details.vote_average, details.vote_count);
	const genres = document.createElement('div'); genres.textContent = details.genres || 'Жанри не вказані';
	const overview = document.createElement('p'); overview.textContent = details.overview || 'Опис відсутній';
	body.append(heading, meta, rating, genres, overview); popover.appendChild(body);
}


async function runEditorFix(filenames) {
	const selected = fixPayload(filenames, hintsCache, mediaTypesCache);
    if (selected.length === 0) return;
    try {
        await FixSelected(selected);
        for (const {filename} of selected) { checkedCache.delete(filename); delete hintsCache[filename]; delete mediaTypesCache[filename]; }
        updateEditorSelection();
        closeEditorBatchPanel();
        switchTab('overview', 'Виправлення');
    } catch (error) {
        alert(`Не вдалося запустити виправлення: ${error}`);
    }
}
// Вбудоване підтвердження (без модальних вікон)
let deleteConfirmTimeout;
let isConfirmingDelete = false;

document.getElementById('btn-delete-selected').onclick = async (e) => {
    const selected = Array.from(checkedCache);
    const btn = e.target;

    if (selected.length === 0) {
        // Замість alert можемо просто блимнути кнопкою або змінити текст на секунду
        const origText = btn.textContent;
        btn.textContent = "👀 Нічого не вибрано";
        setTimeout(() => btn.textContent = origText, 1500);
        return;
    }

    // КРОК 1: Запит підтвердження (перший клік)
    if (!isConfirmingDelete) {
        isConfirmingDelete = true;
        const originalText = btn.textContent;

        btn.textContent = `⚠️ Точно видалити (${selected.length})?`;
        btn.style.backgroundColor = "#8b0000"; // Робимо колір більш темним/тривожним
        btn.style.borderColor = "#8b0000";

        // Скидаємо стан через 3 секунди, якщо користувач передумав
        deleteConfirmTimeout = setTimeout(() => {
            isConfirmingDelete = false;
            btn.textContent = originalText;
            btn.style.backgroundColor = "#d11a2a"; // Повертаємо оригінальний червоний
            btn.style.borderColor = "#b2070f";
        }, 3000);
        return;
    }

    // КРОК 2: Виконання дії (другий клік)
    clearTimeout(deleteConfirmTimeout);
    isConfirmingDelete = false;

    btn.textContent = "⏳ Видалення...";
    btn.style.pointerEvents = "none";
    btn.style.backgroundColor = "#d11a2a";

    try {
        for (const filename of selected) {
            await DeleteMovie(filename);
        }
    } catch (err) {
        console.error("❌ Помилка масового видалення:", err);
        alert(`Не вдалося видалити всі вибрані записи: ${err}`);
    } finally {
        await loadMovies();
        await loadStats();
        // Відновлюємо кнопку після завершення
        btn.textContent = "Видалити вибрані";
        btn.style.pointerEvents = "auto";
    }
};

// Чекаємо на wails:ready перш ніж завантажувати дані
async function loadAppVersion() {
    try {
        const version = await GetAppVersion();
        if (version) document.title = `MovieList ${version}`;
        const versionEl = document.getElementById('app-version');
        const welcomeEl = document.getElementById('welcome-message');
        if (versionEl && version) {
            versionEl.innerText = version;
            document.getElementById('about-version').textContent = version;
        }
        if (welcomeEl && version) {
            welcomeEl.innerText = `Вітаю у MovieList ${version}! Система готова до роботи.`;
        }
    } catch (e) {
        console.error("Не вдалося завантажити версію додатку:", e);
    }
}

const startupNotice = createStartupNotice({
    container: document.getElementById('startup-notice'),
    messageEl: document.getElementById('startup-notice-message'),
    dismissBtn: document.getElementById('startup-notice-dismiss'),
    fetchNotice: GetStartupNotice,
});

EventsOn('wails:ready', () => {
    console.log("⚡ wails:ready событие получено");
    loadAppVersion();
    startupNotice.load();
    loadStats();
    loadMovies();
});

// Також завантажуємо на прямому завантаженні скрипта (не чекаючи на готовність)
console.log("📍 Ініціалізація фронтенду...");
setTimeout(() => {
    console.log("⏱️ Спроба завантажити статистику (через setTimeout)...");
    loadAppVersion();
    startupNotice.load();
    loadStats();
    loadMovies();
}, 500);
