import { matchesCollectionSearch } from './metadata.js';

export function candidateSearchPayload(filename, hints, mediaTypes) {
    return { filename, title: hints[filename] || '', media_type: mediaTypes[filename] || 'auto' };
}

export function reviewReasonLabel(reason) {
    return ({ambiguous_exact: 'кілька близьких точних збігів', low_verification_score: 'низька оцінка перевірки', year_conflict: 'конфлікт року', media_type_conflict: 'конфлікт типу', identity_conflict: 'відхилено автоматичну заміну ідентичності', duplicate_tmdb_id: 'один TMDB ID у різних фільмів'})[reason] || 'потребує ручної перевірки';
}

export function mediaTypeLabel(mediaType) {
    return mediaType === 'tv' ? 'Серіал' : 'Фільм';
}

export function candidateTMDBURL(candidate) {
    const mediaType = candidate.media_type === 'tv' ? 'tv' : candidate.media_type === 'movie' ? 'movie' : '';
    const id = Number(candidate.tmdb_id);
    return mediaType && Number.isInteger(id) && id > 0 ? `https://www.themoviedb.org/${mediaType}/${id}` : '';
}

export function formatRuntime(minutes) {
    const value = Number(minutes) || 0;
    if (!value) return 'тривалість невідома';
    const hours = Math.floor(value / 60), rest = value % 60;
    return hours ? `${hours} год ${rest} хв` : `${rest} хв`;
}

export function formatTMDBRating(average, count) {
    return Number(count) > 0 ? `★ ${Number(average).toFixed(1)} · ${Number(count).toLocaleString('uk-UA')} голосів` : 'Ще немає оцінок';
}

export function candidateConfirmPayload(filename, candidate) {
    return { filename, tmdb_id: candidate.tmdb_id, media_type: candidate.media_type };
}

export function fixPayload(filenames, hints, mediaTypes) {
    return Array.from(filenames, filename => ({ filename, hint: hints[filename] || '', media_type: mediaTypes[filename] || 'auto' }));
}

export function reviewCounts(movies) {
    return {
        unresolved: movies.filter(movie => !movie.tmdb_id).length,
        suspicious: movies.filter(movie => movie.tmdb_id > 0 && movie.needs_review).length,
    };
}

export function filterAndSortEditorMovies(movies, query = '', filter = 'all', sort = 'title') {
    const search = query.trim().toLocaleLowerCase('uk-UA');
    const result = movies.filter(movie => {
        if (filter === 'review' && !(movie.needs_review || !movie.tmdb_id)) return false;
        if (filter === 'unresolved' && movie.tmdb_id) return false;
        return matchesCollectionSearch(movie, search);
    });
    // GetMovies returns insertion order, also used by the library's added sort.
    // Keep that order after filtering so newly added records stay at the bottom.
    if (sort === 'added') return result;
    const title = movie => movie.title_ua || movie.title_en || movie.file_label || movie.filename || '';
    result.sort((a, b) => {
        let difference = 0;
        if (sort === 'year') difference = Number(b.year || 0) - Number(a.year || 0);
        else if (sort === 'rating') difference = Number(b.vote_average || 0) - Number(a.vote_average || 0);
        else if (sort === 'filename') difference = (a.filename || '').localeCompare(b.filename || '', 'uk');
        else difference = title(a).localeCompare(title(b), 'uk');
        return difference || (a.filename || '').localeCompare(b.filename || '', 'uk');
    });
    return result;
}

export function updateEditorSelection(selection, filenames, checked) {
    const next = new Set(selection);
    for (const filename of filenames) {
        if (checked) next.add(filename);
        else next.delete(filename);
    }
    return next;
}

// Refreshes can remove a repaired record from the list without ending its inspection.
// Explicit search/filter changes still restrict selection to their visible results.
export function shouldKeepEditorInspector(filename, movies, visibleMovies, preserveInspector = false) {
    return (preserveInspector ? movies : visibleMovies).some(movie => movie.filename === filename);
}

export function applyMetadataRepair(movies, expected, refreshed) {
    const isTarget = movie => movie?.filename === expected.filename && movie.id === expected.id &&
        movie.tmdb_id === expected.tmdb_id && movie.media_type === expected.media_type;
    const current = movies.find(isTarget);
    if (!current || !isTarget(refreshed)) return movies;
    const fields = ['title_ua', 'title_en', 'plot', 'year', 'genres', 'cast', 'poster_url', 'local_poster_path',
        'vote_average', 'vote_count'];
    const metadata = Object.fromEntries(fields.filter(field => field in refreshed).map(field => [field, refreshed[field]]));
    return movies.map(movie => movie === current ? {...current, ...metadata} : movie);
}

export function candidateStatus(candidates, error = null) {
    if (error?.name === 'AbortError' || /\bcontext cancel(?:l)?ed\b/i.test(String(error))) {
        return {kind: 'cancelled', text: 'Пошук скасовано'};
    }
    if (error) return {kind: 'error', text: `Помилка пошуку: ${error}`};
    if (!candidates || candidates.length === 0) return {kind: 'empty', text: 'Нічого не знайдено'};
    return {kind: 'ready', text: ''};
}

export function scanLifecycleTransition(scanning, eventName) {
    if (eventName === 'scan-started') return true;
    if (eventName === 'scan-finished') return false;
    return scanning;
}

export function cacheEditorValue(cache, filename, value) {
    cache[filename] = value;
    return cache;
}

export function nextEditorFilenameAfterRemoval(visibleBefore, visibleAfter, currentFilename) {
    if (!currentFilename || !Array.isArray(visibleAfter) || visibleAfter.length === 0) return '';
    if (visibleAfter.some(movie => movie.filename === currentFilename)) return currentFilename;
    const remaining = new Set(visibleAfter.map(movie => movie.filename));
    const beforeList = Array.isArray(visibleBefore) ? visibleBefore : [];
    const oldIndex = beforeList.findIndex(movie => movie.filename === currentFilename);
    if (oldIndex >= 0) {
        for (let i = oldIndex + 1; i < beforeList.length; i++) {
            if (remaining.has(beforeList[i].filename)) return beforeList[i].filename;
        }
        for (let i = oldIndex - 1; i >= 0; i--) {
            if (remaining.has(beforeList[i].filename)) return beforeList[i].filename;
        }
    }
    return visibleAfter[0].filename;
}

export function adjacentEditorFilename(visibleMovies, currentFilename, delta) {
    if (!Array.isArray(visibleMovies) || visibleMovies.length === 0 || !delta) return '';
    const index = visibleMovies.findIndex(movie => movie.filename === currentFilename);
    if (index === -1) return delta > 0 ? visibleMovies[0].filename : visibleMovies[visibleMovies.length - 1].filename;
    const nextIndex = index + (delta > 0 ? 1 : -1);
    if (nextIndex < 0 || nextIndex >= visibleMovies.length) return '';
    return visibleMovies[nextIndex].filename;
}

export function shouldHandleEditorArrowKey(event, { panelActive = false, batchOpen = false, dialogOpen = false } = {}) {
    if (!event || (event.key !== 'ArrowUp' && event.key !== 'ArrowDown')) return false;
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return false;
    if (!panelActive || batchOpen || dialogOpen) return false;
    const target = event.target;
    const tag = String(target?.tagName || '').toUpperCase();
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target?.isContentEditable) return false;
    return true;
}

export function editorRowActionKind(movie) {
    if (!movie) return '';
    if (movie.tmdb_id > 0 && movie.needs_review) return 'confirm';
    if (!movie.tmdb_id) return 'variants';
    return '';
}
