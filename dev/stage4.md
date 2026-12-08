# Этап 4 — усиление и доставка

Статус: **этап 4 закрыт.** 4a, 4c, 4d и 4e закрыты; 4b (root-only) перенесён в этап 5
(D4-2). Полный `gate` и матрица 139/139 — зелёные; финальное ревью — PASS во втором
раунде. Тег `stage-4` стоит.

Решения D4-* остаются действующими для этапа 5; продуктовый код этап 4 не меняет, кроме
уже сделанных правок D4-4, D4-10 и D4-13.

## 1. Что уже закрыто

- **4a — crash-тест AC-14:** `src/crash_test.go`, внешний SIGKILL между фазами журнала;
  шаг гейта `crash`. Инварианты: объект либо на месте, либо в корзине; журнал без
  полустрок; `--fsck` называет `staged`; `--restore=<id>` возвращает завершённые
  перемещения. Раунды, где окно не наблюдалось, не засчитываются.
- **4c — аудит AC-24 (NFR-4):** EROFS-тест `TestMoveOnAReadOnlyFilesystemKeepsTheObject`,
  `TestAllowlistDocMatchesTheScanner` + правило обслуживания 6 в `dev/allowlist.md`,
  `TestPurgeHoldsTheJournalLockAcrossTheQuestion`. Таблица errno-сценариев и три
  заметки guard'а разобраны; guard'ы не менялись.
- **4d — доставка:** `doc/trash.1`, `doc/trash.1.ru`, контент-тест
  `TestManPagesCoverTheParserSurface`, четыре раздела README (быстрый старт, миграция
  с `rm`, политика очистки, tmpfs/vfat). Q-5/Q-6 закрыты.
- **4e — пройден.** `gate` — все шаги зелёные, матрица — 139/139 (survived 0, broken 0),
  чек-лист AC-1…AC-27 собран ниже; root-only строки помечены «в этап 5». Финальное ревью —
  PASS во втором раунде: в первом был один major по AC-2 (несуществующий корпусный кейс),
  исправлен.
- **D4-13 — `--restore` по исходному пути:** id только через `--restore=<id>`, операнд —
  всегда путь; смешивать нельзя. Сделано в `src/cli.go`, `src/combinations.go`,
  `src/restore.go`, тесты `restoreoperand_test.go`; FR-52/AC-20 обновлены.

## 2. Действующие решения

**D4-1. Crash-тест — внешний убийца, без швов.** Между фазами FR-42 две формы: до
`rename` (объект на месте) и в зазоре `rename`→commit (объект уже в корзине). Вторая
длится микросекунды, поэтому её раунды best effort; вердикт называет доказанные формы.
Шаг `crash` в гейте красный, если тест скипнулся: гейт обязан иметь медленный `fsync`.

**D4-2. Root-only набор — этап 5.** AC-6 под root, FR-13 root-ветка, `--init` на чужой
uid, e2e owner-mismatch AC-12 (D4-3) и точка монтирования внутри дерева-объекта
выполняются отдельным шагом `root` под контролем пользователя. В этапе 4 эти строки
чек-листа помечаются «отложено в этап 5», не «закрыто».

**D4-3. E2E owner-mismatch AC-12.** Следствие D4-2: кейсы `trashdir_test.go` и
e2e «`--init` на чужой uid» исполняются в root-наборе этапа 5; в этапе 4 остаётся
юнит-покрытие.

**D4-4. Испорченная mountinfo.** Нечитаемая или непригодная таблица даёт одно
предупреждение `trash: warning: mount table unreadable, falling back to device rules`
и выбор корня по device-правилу; молчаливого fallback нет. Закреплено
`TestFallbackWarnsOncePerInvocation`, `TestFallbackStaysSilentWithAUsableTable`,
`TestFsRootOfWarnsOnUnusableTable`, `TestMoveWarnsOnUnusableMountTable`; man-страница
цитирует предупреждение.

**D4-6. Man-страницы.** Две страницы — английская и русская, одинаковое содержание:
опции `rm`-совместимости, `EXTENSIONS (not part of rm)`, отличия от `rm`, предупреждение
D4-4, корзина/журнал/`--purge`, env-хуки, код 130; `---presume-input-tty` не
документируется (FR-58). Существование и содержание проверяет
`TestManPagesCoverTheParserSurface`; рендер — вручную на хосте, в гейт не входит.

**D4-8. Чек-лист AC.** Одна таблица AC-1…AC-27: AC → чем проверяется → статус. Тест
ищется в `src/*_test.go` по имени, шаг — в `scripts/gate.sh`; отдельная колонка с путём
не нужна. 4e сверяет, что все 27 строк закрыты или явно отложены.

**D4-9. Сообщение fsync после удаления.** `cannot flush <dir>` не называет объект —
принято как ограничение, правка продукта не делается.

**D4-10. Блокировка журнала на время вопроса.** `--purge` держит `flock` журнала, пока
вопрос не отвечен: `TestPurgeHoldsTheJournalLockAcrossTheQuestion` сэмплирует `LOCK_NB` из
родителя; после ответа проверяется, что объект удалён и запись осела.

**D4-11. Порог NFR-2 в disk-шаге.** Шаг печатает число и вердикт `under/over 20 ms`, но
не краснеет: порог сформулирован для HDD, а гейт меряет свой том. 4e фиксирует это в
отчёте, не превращая в ассерт.

**D4-12. AC-14 и `--restore`.** Для завершённых перемещений (`trashed`) `--restore=<id>`
возвращает файл буквально. Для прерванного (`staged`) `--restore` отказывает с
«run --fsck», а инварианты AC-14 проверяются через `--fsck`. Это согласовано с FR-52: `--restore` не
чинит чужую недоделанную операцию, а `--fsck` называет её.

## 3. 4e — пройден

- `scripts/gate.sh gate` — `GATE_EXIT=0`, все шаги зелёные. Логи:
  `work/gate-<шаг>-20261208T062320-38304-3588.log`.
- `scripts/gate.sh mutants` — **139/139**, survived 0, broken 0, md5 репозитория до и
  после совпадает. Лог: `work/gate-mutants-20261208T062631-65623-3263.log`.
- Ключевые числа: AC-15 — 1 000 000 файлов за 42.7 мс, 503 syscall, 48 на путях,
  3 `renameat2`, без `getdents`; retry — PASS, окно 5.29 мс, суффикс `-1`; crash — 11 из
  15 раундов доказательные, каждый объект учтён; baseline — 118 кейсов, расходятся только
  5 кейсов собственного `--help`/`--version` контейнерного `rm` 9.7; portbuild — amd64,
  arm64, riscv64, статический ELF; disk — fsync 5574 мкс, 10.8 мс на операнд (NFR-2
  < 20 мс); docrefs — 74 ссылки, 0 FAIL.
- Чек-лист AC-1…AC-27 — ниже. Root-only строки помечены «в этап 5 (D4-2)».
- Финальное ревью этапа субагентом — PASS (раунд 2; раунд 1 — FAIL, находки исправлены).

## 4. Чек-лист AC этапа

| AC | Чем проверяется | Статус |
| --- | --- | --- |
| AC-1 | TestMoveWritesBothJournalPhasesAndLeavesTheOperandGone, TestMoveLandsInTheBasketOfTheFilesystemRoot, TestIndexRoundTrip | закрыт |
| AC-2 | TestWordsThatAreSubcommandsElsewhereAreOperands, TestAC19Filters | закрыт |
| AC-3 | TestAC3ParityCorpus, TestAC3RulesHaveSpecRows, TestAC3RulesRefuseWhatTheyDoNotCover | закрыт |
| AC-4 | TestCheckOperandRefusesDotAndDotdot, TestCheckOperandDotComponentIsRefusedEvenWhenItIsARealDirectory, TestCheckOperandEmptyOperandIsNotTheWorkingDirectory | закрыт |
| AC-5 | TestClassifyOperandFollowsFR9, TestForceHidesOnlyWhatRmHides, TestCheckOperandMissingOperand | закрыт |
| AC-6 | TestInteractiveOptionsDecideFieldByField, TestInteractiveAsksOncePerOperandAndConsumesOneLineEach, TestAlwaysModeStillNamesTheWriteProtectedObject | закрыт; root-часть в этап 5 |
| AC-7 | TestFailsafeIsDecidedByDeviceAndInodeNotByText, TestFailsafeNeedsRecursiveAndPreserveRoot, TestNoPreserveRootKeepsTheRefusalOfFR23, TestPreserveRootAllRefusesAMountPoint | закрыт |
| AC-8 | TestMoveLandsInTheBasketOfTheFilesystemRoot, TestBasketOfANestedMountIsInTheNestedFilesystem, TestFSRootOfAgreesWithTheKernelTable | закрыт |
| AC-9 | TestCheckOperandRefusesPseudoFilesystems, TestPseudoFilesystemRefusalEndToEnd | закрыт |
| AC-10 | TestCheckOperandRefusesFileSystemRoot, TestCheckOperandRefusesOperandsInATrashDirectory, TestCheckOperandRefusesOperandsInTheRenamedBasket | закрыт |
| AC-11 | TestCheckOperandMountedSubtree, TestCheckOperandMountedSubtreeRefusalLeavesNoDescriptor, TestCheckOperandMountsAreNotGuessedWithoutATable, TestMountedSubtreeRefusalOnRealMount | закрыт |
| AC-12 | TestAC12InitMakesStickyRootOwnedBasket, TestAC12RefusesNonRoot, TestAC12RefusesUnsafeBasket | закрыт; root-only кейсы в этап 5 |
| AC-13 | TestCollisionNames, TestMoveSecondFileSameNameTakesASuffix, TestCollisionRetryTakesTheNextSuffix | закрыт |
| AC-14 | TestAC14CrashBetweenPhasesKeepsEveryObject, TestIndexCrashBetweenPhasesKeepsTheStagedRecord, gate step crash | закрыт |
| AC-15 | TestAC15WholeTreeMoveHasConstantCost, gate step ac15 | закрыт |
| AC-16 | TestMoveCarriesASymlinkAndNotItsTarget, TestMoveCarriesAHardLinkWithoutADistinction, TestMoveCarriesADanglingSymlink | закрыт |
| AC-17 | TestOperandLoopFailFastStopsAfterTheFirstError, TestOperandLoopStopsWhenSignalled, TestRealSignalAtTheOnceQuestionEndsTheRunWith130 | закрыт |
| AC-18 | TestAC18ChildMovesOneOperand, TestParallelRunsWriteOneJournal, TestIndexSkipsMalformedLines | закрыт |
| AC-19 | TestAC19ListsExactlyTheMovedObject, TestAC19Filters, TestAC19JsonCarriesNoHumanText, TestListMarksMissingAndOrphan | закрыт |
| AC-20 | TestAC20RestoreReturnsTheObjectToItsPlace, TestAC20RestoreToAnotherDirectory, TestAC20RestoreUnderAFreeName, TestRestoreRefusesAnIDNextToAPathOperand | закрыт |
| AC-21 | TestAC21PurgeRemovesTheNamedObjectAndClosesTheRecord, TestAC21PurgeOlderThanTakesOnlyWhatIsOld, TestAC21PurgeWithoutConfirmationOnNonTTYRefuses, TestPurgeOfADirectoryRemovesTheWholeTree | закрыт |
| AC-22 | TestAC22ReportsEveryKindOfDamage, TestAC22CompactKeepsTrashedDropsSettled, TestAC22IndexNotLargerAfterCompact, TestFsckIsReadOnlyWithoutCompact | закрыт |
| AC-23 | TestCheckOptionConflicts, TestListConflictIsAnsweredBeforeTheStageRefusal, TestHelpHidesTheTestOption | закрыт |
| AC-24 | TestDeletionAllowListIsExact, TestDeletionSurfaceIsPinned, TestAllowlistDocMatchesTheScanner, TestMoveOnAReadOnlyFilesystemKeepsTheObject, TestAFullFilesystemRefusesTheMoveAndKeepsTheObject | закрыт |
| AC-25 | TestDryRunMovesNothingAndPlansTheName, TestDryRunPlansWhereOnlyTheTrashRootExists, TestDryRunRefusedOperandGetsNoPlanLine | закрыт |
| AC-26 | TestHelpCoversEveryOption, TestVersionAndHelp, TestLeadingHyphenHint, gate step portbuild | закрыт |
| AC-27 | TestFilesystemRefusalSaysWhichOperationWasRefused, TestFilesystemRefusalIsNotACollision, TestAJournalFailureDoesNotSwallowTheRefusal | юнит-часть закрыта; живая — если найдётся ФС без `rename2` |

## 5. Дальше — этап 5

4e пройден, ревью PASS; коммит и annotated-тег `stage-4` стоят.

Этап 5 — root-only набор (D4-2/D4-3): шаг `root` в `scripts/gate.sh`, AC-6 под root,
FR-13 root-ветка, e2e owner-mismatch AC-12, `--init` на чужой uid, точка монтирования
внутри дерева-объекта.
