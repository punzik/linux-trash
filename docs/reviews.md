# Ревью этапов

Правило: этап считается завершённым только после независимого ревью субагентом
(AGENTS.md). Формат записи — там же.

## Этап 0 — каркас, корпус поведения rm, quoting

### Раунд 1

- Дата: 2026-11-27
- Вердикт: FAIL
- Ревьюер: subagent (explore, aiserver/main) — статический, без исполняющих инструментов
- Проверки (выполнены основным агентом): `gofmt -l src` — пусто; `go vet ./src` — чисто;
  `go build -o trash ./src` — успешно; `go test ./src/` — ok;
  `TRASH_BASELINE_VERIFY=1 go test ./src/ -run BaselineReproducible` — ok (109 кейсов пересняты с rm 9.11)

| ID | Серьёзность | FR/AC | Находка | Статус |
| --- | --- | --- | --- | --- |
| R0-1 | major | AC-24, NFR-4, FR-30 | Страж удалений не ловил `os.Create`, `os.Rename`, `Truncate`, method-form `.Remove(` | исправлено: паттерны расширены, allow-list теперь `file:pattern`, добавлены TestScanDetectsDeletions (8 видов вызовов) и TestDeletionPatternsCoverDestructiveCalls |
| R0-2 | minor | FR-2b | Реализация отвергала больше комбинаций, чем перечислено в ТЗ | исправлено: FR-2b переписан закрытым списком (rev.4), тесты сверены с ним |
| R0-3 | minor | FR-10, AC-3 | Корпус не покрывал имена с `'` рядом с не printable-байтом; реализация расходилась с rm на `'b` | исправлено: алгоритм переписан как точная машина состояний rm (close/`'`/reopen), корпус дополнен 46 кейсами (включая brute-force `{a, ', ", \, }`, 155 имён) |
| R0-4 | minor | — | `OPERAND_B64` в baseline.sh мог протекать в последующие кейсы на bash ≤ 4.4 | исправлено: переменная сбрасывается внутри run_case и после name_case |
| R0-5 | minor | §6 | Комментарий обещал `TRASH_DIRNAME`, которого нет | исправлено: помечено TODO(stage 1) |
| R0-6 | minor | FR-41 | Поле `utc` ссылалось на FR-31 | исправлено |
| R0-7 | minor | FR-7 | `--help --bogus` → exit 0: проверено по rm 9.11, это getopt-поведение, а не ошибка | исправлено: добавлены 4 кейса корпуса + TestParseArgsInformationalOptionsStopParsing |

### Раунд 2

- Дата: 2026-11-27
- Вердикт: FAIL
- Ревьюер: subagent (general, aiserver/main) — с правом запуска сборки/тестов, без правок (первый прогон уперся в лимит, вердикт выдан коротким продолжением)
- Проверки ревьюера: `gofmt -l src` — пусто; `go vet ./src` — чисто; `go build` — OK (`file`: статический ELF); `go test ./src/ -count=1` — ok; `TRASH_BASELINE_VERIFY=1 ... -run BaselineReproducible` — ok; собственный brute-force сверки котирования с rm

| ID | Серьёзность | FR/AC | Находка | Статус |
| --- | --- | --- | --- | --- |
| R2-1 | major | FR-10, X-9 | `#'b` и `~'b`: rm выбирает форму `"..."`, когда `#`/`~` стоят в начале имени, и одиночную кавычку — в других позициях | исправлено: правило стало позиционным; кейсы `q-form-23-first`, `q-form-7e-first`, `q-form-hash-tilde`; проверка brute-force по 1463 именам (алфавит `# ~ ' a " \  ] [ % =`, длины 1..3) — 0 расхождений |
| R2-2 | minor | FR-6, FR-7 | `--force=yes` печатал имя опции так, как его набрал пользователь; rm печатает `option '--force' doesn't allow an argument` | исправлено; кейсы `force-with-arg`, `recursive-with-arg` |
| R2-3 | minor | AC-24, NFR-4 | Страж не ловил `os.WriteFile`, `syscall.Ftruncate`, `syscall.Rmdir`, `SYS_RENAME*` | исправлено: паттерны дополнены, добавлены строки в TestDeletionPatternsCoverDestructiveCalls; в комментарии зафиксировано, что O_WRONLY без O_TRUNC текстом не ловится и проверяется ревьюером по index.go |
| R2-4 | minor | FR-7 | `trash -f --help` давал «not implemented»; rm печатает help и exit 0 (getopt переставляет операнды) | исправлено: parseArgs сканирует весь argv (информационные опции действуют в точке встреч, операнды переставляются); кейсы `f-then-version`, `operand-then-version`, `version-then-dashdash`, `dashdash-version` |
| R2-5 | minor | — | README ссылался на недостоверное число кейсов и не разделял половины AC-24 | исправлено: число кейсов не упоминается; сказано, что интеграционная половина AC-24 — gate этапа 4 |

Уточнение к R0-6: поле `utc` теперь ссылается на FR-41 и FR-31; FR-31 остаётся ссылкой именно на UTC-формат времени, это соответствует спеке.

### Раунд 3

- Дата: 2026-11-27
- Вердикт: **PASS** (blocker/major нет)
- Ревьюер: subagent (general, aiserver/main) — с правом сборки/тестов, без правок
- Проверки ревьюера: `gofmt -l src` — пусто; `go vet ./src` — чисто; `go build` — OK; `go test ./src/ -count=1` — ok; `TRASH_BASELINE_VERIFY=1 go test -run BaselineReproducible` — ok (все 118 кейсов переиграны и сравнены побайтно); `/tmp/t3 --version` → rc 0; `/tmp/t3 -f --help` → rc 0; собственный прогон 1169 имён через реальный `rm -v` (в т.ч. 256 четырёхбайтных имён, имена только из управляющих байтов, имена 255 байт) — 0 расхождений; `git status` — изменений ревьюер не вносил

| ID | Серьёзность | FR/AC | Находка | Статус |
| --- | --- | --- | --- | --- |
| R3-1 | minor | NFR-8 | В комментариях `src/main.go` и `scripts/baseline.sh` остались литеральные `§` вместо `§` | исправлено |
| R3-2 | minor | FR-7 | Документация `parseArgs` ссылалась на кейсы `f-then-help`, `operand-then-help`, `dashdash-help`, которых в корпусе нет | исправлено: ссылки ведут на реально записанные `*-version`, `help-then-bogus`, `dashdash-version`, `version-then-dashdash` |
| R3-3 | minor | AC-24, NFR-4 | Паттерн `SYS_UNLINK` отсутствовал: `syscall.Syscall(syscall.SYS_UNLINK, ...)` не ловился | исправлено: паттерн и две строки в TestDeletionPatternsCoverDestructiveCalls |

Ревьюер отдельно подтвердил: список `removalOnlyOptions` = закрытый список FR-2b (9 позиций), `--` и `-f`/`-v` соответствуют FR-2b; корпус воспроизводим; на этапе 0 ни один нетестовый путь ничего не создаёт, не переименовывает и не удаляет (нетестовый код пишет только в stdout/stderr); проверка «страж непустой» проходит.

Не проверялось ревьюером: README.md (R2-5), формат `docs/reviews.md`, качество утверждений в `cli_test.go`/`main_test.go` — проверено основным агентом, расхождений не найдено.
