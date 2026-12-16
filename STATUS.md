# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `19522a6` (`main`, `AUDIT-001`)
- **Date:** 2026-12-16

## Last Completed
- **Захищене прийняття AI-гіпотези (`NeedsReview = true`):**
  - У `VerifyHypothesis` / `verifyProposalsWithCompatibility` ([recognition_ai.go](internal/tmdb/recognition_ai.go)) додано `canAcceptUnverifiedProposal`: за `propose`, `hypothesis_title_class == "exact"`, `compatible_candidates == 1`, явного року релізу у файлі (`movie_year_class == 0`, `runtime >= 60`) або strict/explicit TV без hard-rejections кандидат приймається з `NeedsReview = true` та `ReviewReason = "filename_title_unverified"` без послаблення `independentAIProof` для чистого автоприйняття.
  - Оновлено `TestRecognitionActionsUseIndependentEvidenceAndReuseDetails`, додано `TestVerifyHypothesisUnverifiedProposalGuardrails` і `TestDomKoncaVremjonUnverifiedProposalSavedWithReview`; оновлено [AGENTS.md](AGENTS.md) і [RECOGNITION.md](docs/architecture/RECOGNITION.md).
- **Транслітерація та кандидатний пошук (`internal/tmdb`):**
  - Додано диграф `"je": "е"` (`client.go`), оновлено `phoneticForms` (`recognition_rank.go`), додано `reverseCSpelling` (`score > 0`) і `applyManualInfinitive` (`client.go`), fallback у `SearchManualCandidates` (`search.go`) і теги `L1|L2|\d{3,4}Mb` у `recoveryReleaseTag` (`recognition_recovery.go`).
- **Release 3.1.2 (`4561570`):** фіналізовано версію `3.1.2` у `VERSION`, `wails.json`, `frontend/package.json`, `frontend/index.html` та `CHANGELOG.md`.

## Current Focus (WIP)
- Покращення транслітерації та захищене прийняття AI `propose` (`NeedsReview = true` / `filename_title_unverified`) у робочому дереві (очікує рев’ю, без коміту).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`):
  - `02/C-1` (п. 2): зміна ключа серіальної папки `movies.filename` потребує окремого дизайн-рішення та міграції БД.
  - `03/M-3` (п. 2): пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle` потребує офлайн A/B.
  - `02/L-2` (п. 1): відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts` (обмеження Wails v2).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).

## Next Step
- Виконати чисту production-збірку через `build.ps1` і провести ручне приймання за `DESIGN_CHECKLIST.md`.
