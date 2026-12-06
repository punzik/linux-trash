# Этап 3 — корзина: `--list`, `--restore`, `--purge`, `--fsck`, `--init`

Документ — план до кода. Разбивка на подэтапы, gate каждого подэтапа и таблица
«AC → чем проверяется» фиксируются здесь, как требует `AGENTS.md` («Подэтапы внутри
этапа»). Спецификация — `docs/requirements.md` (rev.28); gate этапа — §15; отличия —
§11. Отчёты подэтапов пишутся в §7 этого файла, итог ревью — в `docs/reviews.md`.

Этап 3 — единственный, где программа начинает **удалять**. Всё, что было до него,
перемещало (`renameat2`), и охранка NFR-4 считала любой `unlink` дефектом. Здесь этот
список разрешений перестаёт быть пустым, поэтому план начинается не с опций, а с того,
какие именно вызовы получают право существовать.

## 0. Что уже есть до этапа 3

- **Журнал пишется с этапа 1** (`src/index.go`): `indexRecord` с `id`, `src`, `state`,
  `utc`, `uid`/`gid`, `mode`, `type`, `size`, `dev`, `ino`, `nlink`; двухфазная запись
  `staged` → `trashed` (FR-42), `flock(LOCK_EX)` (FR-43), `mode 0600` (FR-40),
  `byteString` для произвольных байтов в именах (иначе `--restore` не собрал бы имя).
  Константы `stateRestored`/`statePurged`/`stateMissing` объявлены, никто их не пишет.
- **Читатель журнала есть**: `readIndex(dirFD, stderr)` — логическое состояние = последняя
  запись `id` (FR-44), битые строки пропускаются с `index: skipping malformed line <N>`.
  `--fsck` из этого вырастает почти без нового кода, `--list` — тоже.
- **Режимы распарсены**: `modeList`/`modeRestore`/`modePurge`/`modeFsck`/`modeInit`
  (`src/cli.go`), таблица `modePairRules` даёт тексты FR-2a/FR-2b/FR-2c, и юнит-тесты
  (`src/cli_test.go`) проверяют их на уровне `parseArgs`. На границе CLI этого сегодня **не
  видно**: вызов с непостроенной опцией до этих проверок не доходит и отвечает
  `errNotImplemented` (`--list --restore x` → `not implemented at this build stage`). Значит
  AC-23 сейчас проверяется через отказ этапа, а настоящие тексты FR-2a/2b появятся вместе с
  режимами — и AC-23 обязан остаться зелёным уже с ними (проверяется в 3f).
- **Инфраструктура вопросов** — с 2c: чтение ответа, `--force`, `---presume-input-tty`
  (FR-58), отказ при «некому спросить». `--purge` подтверждение берётся отсюда, не с нуля.
- **Корзина и её безопасность** — с 1b/1c: `src/trashdir.go` (каталоги по дескрипторам,
  FR-27), проверки FR-26 (`unsafe trash directory ...`), `fsView.rootOf` для «раздела
  от другого пути» (`--fs`), `--init` нужен ровно этот `rootOf` плюс `mkdir`+`chmod`+`chown`.
- **Guard NFR-4** (`src/unlinkguard_test.go`) сканирует дерево на `os.Remove`,
  `RemoveAll`, `.Remove(`, `syscall.Unlink(at)`, `SYS_UNLINK`, `unlink(`, `O_TRUNC`,
  `Truncate`, `os.WriteFile`, `syscall.Creat` и сверяет находки со `deletionAllowed`,
  который сейчас пуст и **тестом требует, чтобы был пуст** до этапа 3.
- **Среда прогонов** — контейнер (`docs/docker-gate.md`): `bash scripts/gate.sh <шаг>`;
  `root`-эксперименты доступны внутри него через `unshare -m -r` (проверено 2026-12-03:
  `unshare -m -r` и `unshare -U -r` работают от uid 1000), loop-устройств нет.

## 1. Что нужно снять до кода (замеры этапа)

Чисел в этом плане нет нарочно: этап 3 почти не про тайминги, зато весь про поведение,
а поведение без замера — это потом «X-строка рисовалась по коду». Замеры:

1. **Корзина после обычного перемещения.** Одна операция →
  набор объектов, две строки индекса (`staged`, `trashed`), имя `YYMMDDHHMMSS-<basename>`.
  Нужно, чтобы `--list` считал «объект = последняя запись», а не «строка = объект», и
  чтобы `missing`/`orphan` имели определение: файл есть, записи нет; запись есть, файла нет.
2. **`staged` после убийства между фазами.** Убить процесс после `staged` и до
  `trashed`; зафиксировать, есть ли объект в корзине (зависит от того, до или после
  `rename` случилась смерть — обе ветки), и что при этом показывает `--list`.
  Из замера выходит D3-1.
3. **Стоимость `--list` на большой корзине.** Полный обход корзины на 100 000 записей:
  время и пик памяти. Нужен, потому что у `--list` нет бюджета в §14, а «прочитать индекс»
  на корзине из миллиона записей — это ровно то место, где удобная реализация начинает
  тормозить. Решение фиксируется как «read-only, один проход по индексу, никакого
  рекурсивного обхода, кроме поиска orphan» — и проверяется тем же приёмом, что AC-15
  (счёт путёвых вызовов), если обход окажется дороже константы.
4. **`--restore` на имя, обрезанное по FR-31.** Как ведёт себя
  `renameat2` при целевом имени, обрезанном по FR-31: исходное имя может не влезть туда,
  откуда оно пришло. Замер нужен, чтобы D3-2 не решался на глаз.
5. **`rm` здесь не эталон.** У `rm` нет ни `--list`, ни `--restore`.
  Корпус AC-3 (118 кейсов) не меняется и не должен: если после 3a в нём появится дрейф,
  это значит, что этап 3 тронул `rm`-путь, и это blocker.

## 2. Решения, записанные до кода

Все решения приняты пользователем 2026-12-03 вместе с этим планом; в коде они не
пересматриваются. Два из них уехали в спецификацию (rev.29): коды возврата `--fsck` (FR-56)
и принадлежность `--dry-run` перемещению (FR-38).

### D3-1. Что делать с `staged`

`staged` — запись прерванной операции: объект может уже лежать в корзине, а может и нет.
Предложение: `--list` такие записи **показывает** (состояние `staged`, это не ошибка
пользователя, а факт), а `--restore` и `--purge` на таком `id` **отказывают** с текстом
вроде `cannot restore '<id>': operation did not complete (state staged), run --fsck` —
и exit 1. Причина: и то, и другое предполагает решение о судьбе объекта, а данных для
него у программы нет; `--fsck` — единственное место, где уместно сказать, что физически
есть. NFR-4 тут работает в сторону «не трогать».

### D3-2. `--restore` и путь из индекса

Первый случай, когда программа создаёт объект по пути, **прочитанному из файла**. Правила:

- родительский каталог цели **не создаётся**: FR-53 прямо говорит «при отсутствии
  родительского каталога — ошибка по записи». Это снимает большую часть задачи о
  прохождении по симлинкам: создавать нечего;
- цель открывается `renameat2(RENAME_NOREPLACE)` относительно **дескриптора каталога** и
  базового имени, так что симлинк с целевым именем не проводится: занято → сообщение
  FR-53 (`destination exists (use -f)`);
- промежуточные компоненты пути разрешаются как разрешается обычный путь (на этой машине
  `/home/np` — симлинк, отказ по `O_NOFOLLOW` сломал бы нормальное восстановление);
- что гарантируется и что нет, прямо: объект попадает ровно в тот каталог, который
  назван в записи, программа не создаёт каталогов и не перетирает существующее имя; при
  этом сама цепочка компонентов разрешается ядром, и если пользователь или кто-то с правами
  на эти каталоги подменил промежуточный компонент симлинком, `trash` этого не заметит.
  Гарантий «против того, кто владеет путём восстановления» FR-53 не обещает, и придумывать
  их здесь значило бы написать текст, который выглядит безопаснее, чем работает;
- `mode`/`mtime` восстанавливаются из записи; что не удалось (например `chown` неroot) —
  ошибка по записи, объект остаётся в корзине.
  **Поправка (3b, D3-19):** пункт про метаданные в той форме, в которой он был написан, не
  выполняется, и выполнять его нельзя: `mtime` в журнале отсутствует как поле (FR-41 пишет
  `utc` — время удаления), а `mode` из записи применялся быchmod'ом по строке текста поверх
  объекта, который уже принёс свой режим. Объект возвращается тем же inode'ом, поэтому
  `mode` и `mtime` возвращаются сами, и программа их не трогает. Отказ по записи из-за
  `chown` тоже снят: владельца `--restore` не меняет. Действующая формулировка — D3-19;
  здесь пункт оставлен вместо правки, чтобы было видно, что решение менялось, а не «всегда
  так было».

### D3-3. Подтверждение `--purge`

Один вопрос на всю операцию со списком «сколько объектов и сколько байтов», а не по
файлу: `--interactive` для файлов уже есть, путать их — значит сделать `-i` бесполезным.
Ответ по умолчанию — «нет». Отвечать умеет инфраструктура 2c, включая `---presume-input-tty`.
`-f` снимает вопрос (AC-21: `--purge --all` без `-f` на не-TTY → exit 1, файлы целы).
Спрашивается при любой выборке, включая перечисленные `id`, — решено пользователем 2026-12-06,
см. D3-23.

### D3-4. Порядок записи «удалили»

`unlink` → `fsync` каталога корзины → `append(state=purged)` → `fsync` индекса. Между
`unlink` и `purged` может упасть: индекс останется `trashed`, файла нет → `--fsck`
сообщит `missing`. Альтернатива («сначала запись») хуже: после падения объект был бы
удалён, а индекс говорил бы «можно восстановить». D-10 уже выбрал направление:
неопределённость разрешается в сторону «пользователь увидит правду».

### D3-5. Разрешения guard'у — что именно добавляется

`deletionAllowed` перестаёт быть пустым только в 3c, и ровно с такими ключами
(формат — `<файл>:<паттерн>#<порядок>`, один вызов, не файл):

| Ключ | FR | Что удаляет |
| --- | --- | --- |
| `purge.go:syscall.Unlinkat#1` | FR-55 | объект корзины по `unlinkat(dirFD, name, 0)` |
| `fsck.go:syscall.Unlinkat#1` | FR-45, FR-56 | временный файл компакции, если `rename` не состоялся |

Никаких `RemoveAll`, никаких `O_TRUNC` в продукте, никаких «на всякий случай». Тест
`TestNoDeletionCallsOutsideAllowedFiles` требует пустоты списка — эта правка трогает тест
этапа 1, значит по `AGENTS.md` она проверяется отдельным субагентом и попадает в
отчёт 3c отдельной строкой (тот же порядок, что с M13 на 2d).

### D3-6. `--fsck`: код возврата и «исправления» — принято, FR-56 (rev.29)

Принято: `0` — расхождений нет, `1` — хотя бы одно сообщено; записано в FR-56 (rev.29)
вместе со случаем «корзину не удалось прочитать» (тоже `1`, с отдельным сообщением).
Молча выбрать это поведение было нельзя: AC-22 сверяет вывод, а код возврата — то, что
читает скрипт, и «ноль, потому что молча вышли» выглядит успехом.

### D3-7. `--dry-run` и режимы корзины — принято, FR-38 (rev.29)

Отказывать. Правило, как оказалось, уже стоит в таблице FR-2b: `--dry-run` входит в
`removalOnlyOptions` (`src/cli.go`), поэтому отказ приходит как `option --list cannot be
combined with --dry-run`, а не новым текстом. Правка FR-38 (rev.29) фиксирует смысл, чтобы
никто не «доделал» `--purge --dry-run`: у показа удаляемого без удаления уже есть
инструмент — `--list`. Этапу 3 остаётся не сломать правило: на 3c и 3d оно проверяется
кейсами в таблице `src/cli_test.go`.

### D3-8. Формат `--json`

FR-50: валидный JSONL и никакой человек-текст в stdout. Решение: одна строка на запись,
поля = `indexRecord` как есть (`v`, `id`, `src`, `state`, `utc`, `uid`, `gid`, `mode`,
`type`, `size`, `dev`, `ino`, `nlink`) плюс `trash` (путь корзины) и `missing: true` там,
где файл не найден. Имена полей не сокращать: JSON читается скриптами, а сокращения
потом нельзя убрать без поломки. Диагностика — только в stderr.

### D3-9. Чего этап 3 не делает

Не меняет `rm`-путь, не трогает корпус AC-3, не добавляет опций, которых нет в §11/FR,
не реализует `--all` для перемещения, не делает `mkdir` при восстановлении, не чинит
корзину без `--compact`, не добавляет мутантов «на глаз» (см. §4).

### D3-10…D3-19. Решения 3b, принятые пользователем 2026-12-04

`--restore` — первый режим, который создаёт объект по пути, **прочитанному из файла**, и
первый, где ответ программы зависит от того, что в журнале написано. Решения приняты до кода
и подтверждены пользователем; формулировки сообщений — из уже существующего стиля отказов.

| ID | Вопрос | Решение и причина |
| --- | --- | --- |
| D3-10 | запись с пустым `src` (orphan) | Ошибка по записи: `cannot restore '<id>': record has no source path (use --to)`, остальные записи продолжаются. Пустой `src` — это не «путь пустой», а «пути никогда не было»; схема «ошибка по записи, остальные continue» — та, что FR-53 уже задаёт для отсутствующего родителя и нехватки прав |
| D3-11 | `--path=` с пустым значением | Отказ. Пустая строка — не путь, а «`--path` не задан» означает «выбора нет»; разрешить её — значит дать `--restore --path=` выбирать всю корзину, то есть выбор, которого пользователь не делал. Тот же смысл X-25 уже имеет для `--state=` и `--fs=` |
| D3-12 | относительный `src` в журнале | Отказ: `cannot restore '<id>': recorded source is not an absolute path (use --to)`. FR-41 обязывает запись хранить абсолютный путь, значит относительный — повреждение журнала. Разрешать его относительно рабочего каталога нельзя: файл уехал бы туда, где случайно стоял человек, — ровно тот класс молчаливой подмены координат, что дала major 3a с `$PWD` |
| D3-13 | `id` = `.` или `..` | Отказ в **читателе**, там же, где `id` с `/`: такой `id` не может быть именем объекта ни для одного потребителя. Меняет 3a: сегодня `--list` печатает такую запись как `[missing]`, то есть рисует объект, которого физически не может быть (в каталоге `.trash/<uid>` компонент `..` — это сам каталог, а не объект); после правки строка уходит через штатное `index: skipping malformed line N`. Решать в одном месте, а не в трёх, — иначе следующий потребитель обязан вспомнить то, что забыл первый |
| D3-14 | `staged`/`error` по явному `id` | Отказ: `staged` — «operation did not complete (state staged), run --fsck» (D3-1), `error` — «the object was never moved (state error)»: объект не покидал дерево, восстанавливать нечего. Чинить чужую недоделанную операцию `--restore` не уполномочен — это работа `--fsck` |
| D3-15 | `--to=<dir>` | Каталог обязан существовать: программа каталогов не создаёт (D3-2, FR-53). `--to`, указывающий внутрь корзины, отказывается: восстановленный объект следующий `--list` посчитал бы orphan'ом, то есть режим сам создал бы расхождение, которое обязан показывать. Тот же смысл, что FR-24 несёт перемещению. Сравнение — по именам компонентов разрешённого пути (не по префиксу `<root>/.trash`), поэтому отказ находит и корзину на другой файловой системе, и симлинк, ведущий в корзину; цена та же, что у X-11 на стороне удаления: обычный каталог, который просто называется `.trash`, тоже перестаёт быть целью — в README это сказано |
| D3-16 | `--all` | Выбираются все живые записи; всё, что восстановить нельзя, сообщается в stderr с причиной, и итог — exit 1. Молча «не подошло» не остаётся: режим, который молча пропускает объекты пользователя, 3a уже знала в виде major |
| D3-17 | коды возврата | 0 — восстановлено всё выбранное; 1 — хоть одна запись не вышла; `--restore` без выбора — 1 (FR-52); отсутствующая корзина при `--all` — 0 с одной строкой в stderr (`nothing to restore`): выбора это не отменяет, а ошибки нет |
| D3-18 | вывод об успехе | Успех молчит, stderr несёт только ошибки — как `rm`. `-v` с `--restore` запрещён правилами комбинаций (`modePairRules`), а отдельная строка об успехе была бы новым пользовательским обещанием, которого нет ни в одной FR: это правка спецификации, а не кода |
| D3-19 | владение и метаданные | `mode` и `mtime` возвращаются сами: `rename` их не меняет, chmod/chown в Restore не нужны. **Применять `mode` из записи поверх объекта — не восстановление, а перезапись:** журнал — файл, который правят руками, а `mtime` в журнале отсутствует как поле (FR-41 пишет `utc` — время удаления, а не время изменения), так что «применить запись» означало бы chmod по строке текста и ничего про mtime. Объект — источник истины, запись описывает перемещение. Владелец не восстанавливается: без `CAP_CHOWN` это невозможно, в AC-20 его нет; объект после возврата принадлежит тому, кто восстановил. Записано здесь, чтобы не выглядело забытым |
| D3-20 | что значит `--path=<orig>` | Значение — исходный путь объекта (FR-52), и выбирает оно ровно два случая: запись с `src`, равным значению, и записи, `src` которых лежит внутри значения как в каталоге. Сравнение по целым компонентам, а не по подстроке: `--list` ищет операндом подстроку (FR-50), и для чтения это безопасно, а для записи подстрока вернула бы объекты из `--path=/srv/tra` вместе с `/srv/other`, то есть молча расширила бы запись. Значение разрешается так же, как перемещение разрешает операнд (каталог — через дескриптор, L-10): в журнале лежит разрешённый каталог, и текстовое сравнение не нашло бы объект, путь к которому прошёл через симлинк |
| D3-21 | `--path`, под который ничего не попало | Ошибка, exit 1: `trash: no entry recorded from '<path>'`. `--path` называет конкретное место, как и `id`, а unknown `id` уже стоит exit 1; молчать при успешном коде означало бы оставить пользователя проверять глазами, вернулся ли объект. `--all` при пустой выборке — наоборот, exit 0: он называет область, а пустая область — полный ответ (D3-17 про отсутствующую корзину тот же) |
| D3-22 | снимок журнала под блокировкой | Выборка `--restore` сделана до `flock`, а `flock` берётся только когда есть что восстанавливать. Под блокировкой журнал и корзина перечитываются, и каждая выбранная запись перечитывается по новому снимку: id, которого в журнале больше нет, становится unknown (тот же текст, что и у unknown до блокировки), а состояние судится по **свежей** записи. Иначе параллельное восстановление освободило бы имя, новое перемещение занял бы его (тот же `id` — та же секунда и то же имя), и `--restore` унёс бы чужой объект по пути чужой записи. Перемещение перечитывает журнал под тем же `flock` (прецедент в FR-32), и режим, который пишет, не может быть тем, кто это правило пропускает. Диагностика битой строки печатается один раз: перечитывание под блокировкой — с `io.Discard`. Под блокировку уходит **запись**, а не фильтр: `--path` отобрал id по прежнему снимку, и если за это окно освободившееся имя заняла новая запись, объект уедет по `src` из свежей записи, а не из той, что попадала под `--path`. Это выбранное молчание, а не недосмотр: переопределять смысл селектора задним числом хуже, чем восстановить объект туда, куда прямо сейчас говорит журнал |

### D3-23…D3-26. Решения 3c, принятые до кода

| ID | Вопрос | Решение и причина |
| --- | --- | --- |
| D3-23 | спрашивать ли подтверждение при перечисленных `id`, или только при `--all`/`--older-than` | **Спрашивать всегда.** Принято пользователем 2026-12-06. `--purge <id> <id>` удаляет ровно столько же необратимо, сколько `--purge --all`, и аргумент «пользователь сам назвал id» не меняет объёма потери: id он берёт из `--list`, где объект выглядит так же живым, как любой другой. Единое правило не оставляет ветки, где разрушение происходит без вопроса, и не заставляет запоминать, в каком случае программа спросит. `-f` снимает вопрос явно; не-TTY без `-f` — отказ с exit 1 и целыми файлами (AC-21, тексты D3-3) |
| D3-24 | сколько объектов и сколько байтов в вопросе | Одна строка с количеством объектов и суммарным размером по записям `size`; записи без объекта (`missing`) в счёт **попадают**, но в размер не входят: у них нет байтов, и обещать освобождение того, чего уже нет, — значит соврать в строке, на которую человек отвечает. Для `missing` в строке стоит отдельная пометка. Причина попасть в счёт: удаляется запись, а не только содержимое, и пользователь вправе знать, что часть ответа — уже дырки в журнале |
| D3-25 | объект, у которого запись есть, а файла в корзине нет | Удаляется наравне с живыми: `--purge` убирает запись корзины, а «файла нет» не отменяет, что запись лежит в `index.jsonl` и будет лежать там, пока её не уберут. Молча пропустить такую запись — значит оставить журнал с мусором и сделать `--fsck` обязательным продолжением каждой чистки |
| D3-26 | `--older-than` и нечитаемый `utc` | Нечитаемый `utc` — повреждение записи: она **не** считается старой и не удаляется, а сообщается в stderr как повреждение (D3-12 про относительный `src` — тот же смысл: молчаливое «повреждение = подходит под селектор» удаляло бы объекты по принципу «авось»). `--all` такую запись тоже берёт: он называет область целиком, и отказ от повреждённой записи оставил бы её навсегда |

## 3. Разбивка

Порядок выбран по возрастанию разрушительности: сначала только читаем, потом пишем в
исходное место, потом удаляем.

### 3a — `--list` (FR-50, FR-51, FR-44; AC-19)

Чтение индекса, фильтры (`id`, подстрока `src`, `--all`, `--fs=<path>`, `--state=<s>`),
human-таблица `ID DATE(UTC) TYPE SIZE SOURCE` + итоговая строка, `--json`, пометки
`missing` и `orphan`. Read-only: ни одного `openat(..., O_CREAT)` вне существующего
пути, ни одной записи.

Gate: AC-19 целиком; `--state`, `--fs`, `--json` — по FR-50; NFR-9 (`nfr9`); отсутствие
дрейфа корпуса; hygiene. Тестовый слой: фикстура корзины собирается **программой**
(перемещением), а не пишется руками, иначе проверяется формат, которого продукт не пишет.

### 3b — `--restore` (FR-52, FR-53, FR-54; AC-20) — закрыт: `400cb3b`, тег `stage-3b`

Возврат в `src`, запись `restored`; занятая цель → ошибка FR-53; `-f` →
`<basename>.restored-<N>`; `--to=<dir>`; `--path=<orig>`; отсутствие выбора → текст FR-52.
D3-1, D3-2 (с поправкой D3-19) и D3-10…D3-22 здесь.

Открытое решение, с которым 3b открывалось (пустой `src` у осиротевшей записи и пустое
значение `--path=`), закрыто в D3-10 и D3-11; к нему добавились D3-20 и D3-21 — правила
`--path` спека не описывает, а для режима записи их надо было выбрать до кода.

Коды возврата (D3-17): 0 — восстановлено выбранное; 1 — хоть одна запись не вышла, и
отсутствие выбора; пустая корзина при `--all` — 0 с одной строкой в stderr (одинаковой для
отсутствующей и для пустой корзины, N-2 ревью). Успех молчит (D3-18): `-v` с `--restore`
запрещён правилами комбинаций, отдельной строки об успехе FR не обещает.

Код разделён по разрушительности: `restore.go` — выбор (read-only), `restoreops.go` —
одна запись = один `renameNoReplace`; весь список разрушающих мест режима помещается в
один экран, и `deletionAllowed` остаётся пустым (guard этапа 4 проверяет его на `--purge`).
Корзина открывается точкой входа `--list` (`openTrashDirsReadOnly`): `--restore` не создаёт
ни корзины, ни каталогов по пути цели.

Gate: AC-20 целиком — круг «переместили → `--restore <id>` → объект на месте с исходными
mode/mtime, в журнале `restored`», занятая цель, `-f` → `.restored-1`, `--to`, отсутствие
выбора; байтовое имя через `byteString`; `--restore` не трогает метаданные объекта по
записи (L-22). Прогоны: `gate` зелёный; матрица — `M53`…`M74` новые, прогон на финальном
дереве **обязан быть переигран целиком** (см. отчёт §7: предыдущий лог потерян).

Ревью первого раунда (FAIL: 1 major, 2 minor) закрыто до второго раунда: цель, вычисленная
из `src` записи, не проверялась на «внутри корзины» (правилo D3-15 живёт теперь на общем
месте — после открытия каталога цели, через её дескриптор); снимок журнала брался до `flock`
(перечитывание под блокировкой — D3-22); D3-2 оставлял в силе обещание chmod-ить по записи,
что отменил D3-19 (внёс поправку в текст решения, а не перезаписал его).

### 3c — `--purge` (FR-55, FR-54; AC-21) — первый легальный `unlink`

`--purge <id>...`, `--all`, `--older-than=<Nd|Nh|Nm>`; подтверждение D3-3; `-f`;
`fsync` каталога; запись `purged`; D3-4. Сюда же — правка `deletionAllowed` (D3-5) и
правка guard-теста, требующего пустоты.

Gate: AC-21 целиком; **ревью отдельным субагентом** за щит guard'а (правки охранки);
тест «`--purge` не трогает ничего из того, что не названо» — на фикстуре, где в корзине
лежат лишние объекты; `unlink` ровно на то имя, которое выбрал пользователь.

Что 3b обязала учесть до того, как в 3c появится первая строчка удаления:

- **Снимок — под блокировкой (D3-22, уже сформулировано как правило режима, а не как
  правка `--restore`).** Для удаления это важнее, чем для восстановления: у `--restore`
  неверное знание стоит испорченной записи, у `--purge` — объектом. Порядок обязан быть:
  `openIndex` (она берёт `flock`) → `readIndex` → `basketNames` → выборка → удаление;
  перечень «что удалено» сверяется с тем же снимком. Тест на контракт — как
  `TestRefreshSelectionJudgesTheJournalUnderTheLock`, только для выборки на удаление.
- **`usableObjectID` — единственное место, где `id` перестаёт быть подозрительным**; проверять
  `.`/`..`/`/` по месту удаления — второй источник правды, и он однажды разойдётся с первым.
- **Разрушающий вызов один, и он в одном файле** (как `restoreops.go` для 3b): весь список
  мест, где `--purge` что-то удаляет, обязан помещаться на один экран, `fsync` каталога —
  до записи `purged`, а не после.
- **`deletionAllowed` перестанет быть пустым (D3-5)** — единственный за проект случай править
  охранку: вместе с `unlinkguard_test.go`, который требует пустоты. Ревьюер 3c смотрит именно
  щит: чтобы список нельзя было расширить молча (`TestDeletionAllowListIsExact`,
  `TestNonStdlibDestructiveCallIsRefused` должны оставаться зелёными).
- **Селектор `--older-than` судит по `utc`** — это время удаления (FR-41), а не `mtime`
  объекта; нечитаемый `utc` — повреждение записи, оно не считается «старым» и не удаляется
  молча. Значение — только через `=` (хвост §8); строка §11 обязана появиться к gate этапа.
- **Подтверждение D3-3** — отдельное решение про tty и `-f`: что именно печатается, что
  читается со stdin, и что происходит не с tty (не должно ни ждать вечно, ни удалять молча).
- **Прогон матрицы в цикле правок — затронутые строки, полная — на замороженном дереве**; долгий
  прогон смотреть `docker logs -f`, а не перенаправленный файл (`docs/gate-speedup.md`).

### 3d — `--fsck` и `--compact` (FR-56, FR-45, FR-44; AC-22)

Сверка индекса с содержимым: `missing`, `orphan`, `staged`, malformed; `--compact` —
перезапись индекса (`tmp` + `fsync` + `rename` + `fsync` dir под `flock`), сохраняющая
все `trashed` и убирающая `restored`/`purged`; после компакции размер индекса не больше
исходного. D3-6 решается до кода.

Gate: AC-22 целиком; «после `--compact` восстановить всё, что можно было восстановить
до неё»; битые строки не блокируют (`--fsck` обязан отработать на повреждённом файле);
второй `--fsck` после первого — идемпотентен.

### 3e — `--init` (FR-57, FR-26; AC-12)

`--init <path>...`: `.trash` в корнях разделов, `1777 root:root`, `<uid>` → `0700`,
идемпотентность, `-v`, отказ не-root'у, `unsafe trash directory ...` на небезопасной
корзине. Проверяется в `unshare -m -r` внутри контейнера (шаблон — тесты 1d и 2d):
реальная таблица монтирования хоста не трогается.

Gate: AC-12 целиком, включая root-половину (это первый случай, когда root-тест обязателен,
а не отложен на этап 4); «`chmod 0777` без sticky» и «`chown` на другого» → отказ.

### 3f — gate этапа 3

Пересъёмка: AC-12, AC-19…AC-23; матрица мутантов с новыми ID (§5); README (статус,
раздел §11 — если что-то из решений выше окажется отличием от `rm`, строка обязана
появиться до gate, а не после); `docs/handoff.md`; финальное ревью этапа.

## 4. AC этапа — чем проверяется

| AC | Что требует | Чем проверяется | Подэтап |
| --- | --- | --- | --- |
| AC-19 | `--list` показывает ровно удалённый объект; human-таблица + итоговая строка; `--json` — только JSONL; фильтры | `src/list_test.go` — область и фильтры: TestAC19ListsExactlyTheMovedObject, TestAC19AllShowsBothDirectories, TestAC19Filters; `src/listtable_test.go` — форма человек-вывода: TestAC19HumanTableAndSummaryLine, TestAC19OrdersEntriesBytewise, TestAC19ScopeIsTheDirectoryNotAPrefixOfIt, TestDirPartOfForms; `src/listjson_test.go` — машинный вывод и байты: TestAC19JsonCarriesNoHumanText, TestAC19JsonCarriesTheRecordValues, TestAC19JsonIdSurvivesTheDocumentedDecoding, TestAC19JsonCarriesTheBasketPathBytes; `src/liststates_test.go` — состояние против пометки (L-11) и отказы: TestListReportsAnErrorRecordTheWayTheJournalLeftIt, TestStagedRecordSurvivesTheMissingMark, TestListSkipsSettledRecords, TestListSurvivesARelativeSourcePath, TestListRefusesAnEmptyOperand; `src/listdamage_test.go` — корзина, которой нельзя верить, и read-only: TestListMarksMissingAndOrphan, TestListDoesNotListTheJournal, TestListOnAbsentBasketIsNotAnError, TestListIsReadOnly, TestListRefusesUnsafeBasket, TestListNamesSurviveBytes, TestOrphanIsOutOfTheDefaultScope, TestJSONCarriesTheMarks; `src/listfs_test.go` — раздел, рабочий каталог, комбинации: TestListRefusesAnUnusableFSOption, TestListStateEmptyIsRefused, TestListConflictIsAnsweredBeforeTheStageRefusal, TestFSSelectorIsResolvedTheWayTheMoveResolves, TestFSSelectorOfAFileNamesItsFilesystem, TestUnreadableWorkingDirectoryIsAnError, TestWorkingDirectoryIsTheKernelPathNotPWD | 3a |
| AC-20 | `--restore` возвращает ровно в `src` с `mode`/`mtime`, пишет `restored`; занятая цель → exit 1, объект в корзине; `-f` → `<name>.restored-1`; `--restore` без выбора → FR-52; `--to=/tmp/z` кладёт в `/tmp/z` | `src/restore_test.go` — круг, метаданные и журнал: TestAC20RestoreReturnsTheObjectToItsPlace (on place, mode+mtime, `restored` с исходным `src`), TestAC20RestoreOfADirectoryIsTheWholeTree, TestAC20RestoreUnderAFreeName (`.restored-1`, сосед цел), TestRestoreOccupiedDestinationIsAnErrorWithoutForce (текст FR-53, объект и запись целы), TestRestoreDirectoryWithoutForceRefusesTheOccupiedParent, TestRestoreNeedsNoSpecialPermissionsForAnotherUsersObject, TestRestoreLeavesNoTraceOnAMissingParent, TestRestoreTwiceInARowIsAnErrorOnTheSecondRun; `src/restorefree_test.go` — счётчик свободного имени: TestRestoreUnderTwoOccupiedNamesTakesTheSecondSuffix; `src/restoreto_test.go` — `--to`: TestAC20RestoreToAnotherDirectory, TestRestoreToDoesNotCreateDirectories, TestRestoreToRefusesTheBasket; `src/restoresel_test.go` — селекторы и коды (FR-52, D3-16, D3-17, D3-20, D3-21): TestRestoreWithoutASelectionIsFR52, TestRestoreNamesEveryUnknownIDItWasGiven, TestRestoreNamesAPathOperandAsTheWrongKindOfName, TestRestoreAllRestoresEveryLiveRecord, TestRestorePathSelectsTheRecordsOfOneSourcePath, TestRestorePathNamesAPathItHasNoRecordsFor, TestRestorePathSelectsOneFileAndNotItsNeighbours, TestRestoreSucceedsInSilenceIsD318, TestRestoreRejectsTheVerbosityOption, TestRestoreRefusesAnEmptyOptionValue, TestRestoreOfASymlinkReturnsASymlink, TestRestoreRoundTripPreservesBytesInTheName; `src/restoredamage_test.go` — журнал, которому нельзя верить (D3-10…D3-14, D3-19): TestRestoreRefusesARecordWithNoSourcePath, TestRestoreRefusesARelativeSource, TestRestoreWithToTakesOnlyTheNameFromARelativeSource, TestRestoreRefusesADotAsAnID, TestRestoreRefusesAStagedRecord, TestRestoreRefusesAnErrorRecord, TestRestoreRefusesARecordWithNoObject, TestRestoreRefusesAStateItDoesNotKnow, TestRestoreSelectorsSkipSettledRecords, TestRestoreReportsABrokenJournalLineAndKeepsGoing, TestRestoreOnAnAbsentBasketDoesNotCreateOne, TestRestoreLeavesTheBasketUsableAfterAFailure, TestRestoreDoesNotFollowASymlinkAtTheDestination, TestRestoreDoesNotTouchTheObjectMetadataFromTheRecord | 3b |
| AC-21 | `--purge --all` без `-f` на не-TTY → exit 1, файлы целы | новый purge_test.go: TestAC21PurgeWithoutConfirmationOnNonTTYRefuses и позитивная половина (с `-f` объекты удалены, в индексе purged) | 3c |
| AC-22 | `--fsck --compact`: `trashed` сохранены, `restored`/`purged` убраны, размер индекса не больше исходного, после неё восстанавливается всё восстанавливаемое | новый fsck_test.go: TestAC22CompactKeepsTrashedDropsSettled, TestAC22IndexNotLargerAfterCompact, TestAC22EverythingRestorableAfterCompact | 3d |
| AC-12 | `--init`: `.trash` `1777 root:root`, `<uid>` `0700`; небезопасная корзина → `unsafe trash directory ...`; не-root → отказ | новый init_test.go: TestAC12InitMakesStickyRootOwnedBasket (в unshare -m -r), TestAC12RefusesUnsafeBasket, TestAC12RefusesNonRoot | 3e |
| AC-23 | `--list --restore x` → ошибка FR-2a; `--restore x -r` → ошибка; `--restore` без id/`--path`/`--all` → текст FR-52; `--purge` без операндов и без `--all`/`--older-than` → ошибка; `--all` без режимной опции → ошибка | таблица в `src/cli_test.go` существует; к ней добавляются кейсы, ожидающие тексты FR-2a и FR-52, а не errNotImplemented | 3f |

Имена тестов в этой таблице — **намерения**, поэтому без обратных кавычек:
`scripts/docrefs.py` правит ссылки на то, чего в дереве нет, и план не должен притворяться
отчётом. Файлы закрытых подэтапов стоят в обратных кавычках: они есть в дереве, и docrefs
проверяет такую ссылку так же, как ссылку в отчёте. Если в коде имя окажется другим, отчёт
подэтапа (§7) обязан переписать таблицу,
а не оставить её врать. AC-23 сегодня зелёный «временно» — через отказ этапа; в 3f он
обязан остаться зелёным с настоящими сообщениями FR-2a и FR-52.

## 5. Мутанты этапа

Матрица растёт только под решения, которые что-то значат для пользователя, — «ещё один
мутант на пустое место» не добавляется. Каждому мутанту нужен тест, который его убивает,
и объявляется он в `scripts/mutants.py` в тот же день, что и тест.

Нумерация: сейчас в матрице идентификаторы `M1`…`M74` и 100 мутантов: строка матрицы
может менять не одно совпадение, а несколько (`counts`), поэтому мутантов больше, чем
идентификаторов. `M23` был снят на этапе 1 (мутант над
*формулировкой* диагностики, после D-26 нестоящий полного прогона), и новый смысл на него
не надевается: читатель лога, видящий `M23`, должен видеть то же, что видел перед этим.
По той же причине `M32` остался vacant: 3a брала номера подряд за планировавшимся `M29`, и
освободившийся номер не передаётся следующему смыслу — дешевле дырка в нумерации, чем одно
и то же имя с двумя значениями в двух логах.

| ID | Что ломает | Чем убивается | Этап |
| --- | --- | --- | --- |
| `M24-purge-ignores-confirmation` | `--purge` на не-TTY без `-f` удаляет вместо отказа | AC-21: файлы целы, exit 1 | 3c |
| `M25-purge-unlinks-the-uid-dir` | удаляет каталог `<uid>` вместо объекта | guard + тест «лишние объекты целы» | 3c |
| `M26-restore-overwrites-destination` | *снята, смысл не назначается*: мутант требует вместо `renameat2(RENAME_NOREPLACE)` обычный `rename`, то есть нового разрушающего вызова в `sys_linux.go` — того, чего guard этапа не пропустит. Смысл закрыт другими строками: `M66` (переставленные дескрипторы rename) и `M65` (нумерация свободного имени) | — | 3b |
| `M27-restore-drops-the-mode` | *снята, смысл не назначается*: D3-19 решил, что `mode` из записи не применяется вовсе (тот же inode приносит его сам), поэтому «не применить mode» больше не поломка. Ветка закрыта тестом `TestRestoreDoesNotTouchTheObjectMetadataFromTheRecord`, мутант над ним смысла не имеет | — | 3b |
| `M28-compact-drops-trashed` | `--compact` выбрасывает `trashed` | AC-22: после компакции объекты восстанавливаются | 3d |
| `M29-list-counts-rows-not-objects` | журнал читается «первая строка важнее последней» | TestAC19JsonCarriesNoHumanText (`state` после перемещения) | 3a |
| `M30-fsck-stops-at-malformed` | битая строка обрывает сверку | AC-22: остальные строки проверены | 3d |
| `M31-init-without-sticky` | `--init` делает `0777` вместо `1777` | AC-12: `unsafe trash directory` на повторном `--init` | 3e |
| `M32` | *vacant, смысл не назначается* | — | — |
| `M33-list-never-marks-missing` | объект из корзины не помечен `missing` | TestListMarksMissingAndOrphan, TestJSONCarriesTheMarks | 3a |
| `M34-list-marks-settled-as-live` | settled-запись считается описывающей объект | TestListSkipsSettledRecords | 3a |
| `M35-list-creates-the-basket` | `--list` открывает корзину на запись | TestListOnAbsentBasketIsNotAnError | 3a |
| `M36-list-json-lossy-strings` | `id`/`src` в JSON идут голыми строками (U+FFFD вместо байта) | TestListNamesSurviveBytes | 3a |
| `M37-list-fs-selector-not-resolved` | `--fs` сопоставляется с таблицей монтирований текстом | TestFSSelectorIsResolvedTheWayTheMoveResolves | 3a |
| `M38-list-swallows-the-scope-errno` | errno `getcwd` проглочен, область становится пустой | TestUnreadableWorkingDirectoryIsAnError | 3a |
| `M39-list-mark-overwrites-the-state` | пометка `missing` перетирает состояние журнала | TestStagedRecordSurvivesTheMissingMark, TestJSONCarriesTheMarks | 3a |
| `M40-list-scope-taken-from-pwd` | рабочий каталог берётся из `$PWD`, если `$PWD` и `.` — один объект | TestWorkingDirectoryIsTheKernelPathNotPWD | 3a |
| `M41-list-cuts-a-source-without-a-directory` | `src` без `/` режется как `src[:-1]` (паника) | TestListSurvivesARelativeSourcePath | 3a |
| `M42-list-json-drops-the-record-fields` | из `--json` убраны `uid`/`gid`/`mode`/`dev`/`ino`/`nlink` | TestAC19JsonCarriesNoHumanText, TestAC19JsonCarriesTheRecordValues | 3a |
| `M43-list-unsorted-output` | список перестаёт сортироваться побайтово | TestAC19OrdersEntriesBytewise | 3a |
| `M44-list-scope-matched-by-prefix` | область — префикс `src` вместо равенства каталогу | TestAC19ScopeIsTheDirectoryNotAPrefixOfIt | 3a |
| `M45-list-loses-the-root-directory` | `dirPartOf("/f")` перестаёт давать `/` | TestDirPartOfForms | 3a |
| `M46-list-human-date-column-constant` | колонка `DATE(UTC)` печатает константу | TestAC19HumanTableAndSummaryLine | 3a |
| `M47-list-orphan-date-not-the-object` | дата orphan'а больше не mtime объекта | TestListMarksMissingAndOrphan | 3a |
| `M48-list-error-record-marked-missing` | `error`-запись получает ложную пометку `missing` | TestListReportsAnErrorRecordTheWayTheJournalLeftIt | 3a |
| `M49-list-state-error-selects-nothing` | `--state=error` не выбирает ничего | TestListReportsAnErrorRecordTheWayTheJournalLeftIt | 3a |
| `M50-list-json-lossy-basket-path` | путь корзины в `--json` — простая строка (U+FFFD) | TestAC19JsonCarriesTheBasketPathBytes | 3a |
| `M51-list-accepts-an-empty-operand` | пустой операнд принимается и снимает область | TestListRefusesAnEmptyOperand | 3a |
| `M52-list-sorted-by-source-not-id` | список сортируется по `src`, а не по `id` | TestAC19OrdersEntriesBytewise | 3a |
| `M53-restore-writes-the-destination-into-the-record` | в `restored` пишется путь, куда объект поставили, вместо пути, откуда его забрали | TestAC20RestoreToAnotherDirectory | 3b |
| `M54-restore-creates-the-basket-it-was-asked-to-read` | вместо read-only точки входа берётся та, что создаёт корзину | TestRestoreOnAnAbsentBasketDoesNotCreateOne | 3b |
| `M55-restore-accepts-a-settled-record` | улаженная запись перестаёт быть историей и становится инструкцией | TestRestoreTwiceInARowIsAnErrorOnTheSecondRun | 3b |
| `M56-restore-completes-a-staged-move` | `staged` восстанавливается вместо отказа в пользу `--fsck` | TestRestoreRefusesAStagedRecord | 3b |
| `M57-restore-resolves-a-relative-source-against-the-cwd` | относительный `src` перестаёт быть повреждением | TestRestoreRefusesARelativeSource, TestRestoreRefusesARecordWithNoSourcePath | 3b |
| `M58-restore-accepts-a-destination-inside-the-basket` | цель внутри корзины перестаёт отказываться — с любой из двух сторон: `src` записи и `--to` | TestRestoreToRefusesTheBasket, TestRestoreRefusesARecordWhoseSourceIsInTheBasket, TestRestoreRefusesARecordWhoseSourceIsInAnotherBasket | 3b |
| `M59-restore-treats-no-selection-as-all` | `--restore` без селектора перестаёт отказываться (FR-52) | TestRestoreWithoutASelectionIsFR52 | 3b |
| `M60-restore-all-selects-settled-records` | `--all` начинает выбирать улаженные записи | TestRestoreSelectorsSkipSettledRecords | 3b |
| `M61-restore-path-selector-matched-by-prefix` | `--path` сравнивается префиксом, а не целым компонентом | TestRestorePathSelectsOneFileAndNotItsNeighbours | 3b |
| `M62-restore-reports-success-after-a-refused-record` | часть записей не вышла, а код — 0 | TestRestoreOccupiedDestinationIsAnErrorWithoutForce и ещё 15 | 3b |
| `M63-restore-ignores-whether-the-object-is-there` | отсутствие объекта в корзине перестаёт проверяться | TestRestoreRefusesARecordWithNoObject | 3b |
| `M64-journal-reader-accepts-a-dot-as-an-id` | читатель журнала пропускает `.`/`..` | TestIndexRefusesADotAsAnID, TestRestoreRefusesADotAsAnID | 3b |
| `M65-restore-free-name-starts-at-two` | свободное имя начинается с `.restored-2` вместо `.restored-1` | TestAC20RestoreUnderAFreeName | 3b |
| `M66-restore-reverses-the-rename` | дескрипторы источника и цели меняются местами | TestAC20RestoreReturnsTheObjectToItsPlace и ещё 17 | 3b |
| `M67-restore-forgets-the-ids-it-could-not-find` | неизвестный id не сообщается и не влияет на код возврата | TestRestoreNamesEveryUnknownIDItWasGiven | 3b |
| `M68-restore-accepts-an-empty-option-value` | `--path=`/`--to=` пустое значение перестаёт отказываться | TestRestoreRefusesAnEmptyOptionValue | 3b |
| `M69-restore-is-silent-about-a-path-that-matched-nothing` | `--path` без совпадений молчит и не роняет код | TestRestorePathNamesAPathItHasNoRecordsFor, TestRestoreSelectorsSkipSettledRecords | 3b |
| `M70-restore-leaves-the-record-trashed` | вместо `restored` дописывается `trashed` | TestAC20RestoreReturnsTheObjectToItsPlace и ещё 5 | 3b |
| `M71-refresh-selection-kept-the-record-from-before-the-lock` | под блокировкой используется запись, запомненная до неё (D3-22) | TestRefreshSelectionJudgesTheJournalUnderTheLock | 3b |
| `M72-refresh-selection-kept-the-object-it-thought-was-there` | присутствие объекта в корзине не перечитывается под блокировкой | TestRefreshSelectionKeepsTheObjectThatWentAway | 3b |
| `M73-refresh-selection-dropped-a-record-that-was-gone` | исчезнувшая запись не сообщается и не влияет на код возврата | TestRefreshSelectionJudgesTheJournalUnderTheLock | 3b |
| `M74-restore-stacks-the-free-name-suffix` | следующий кандидат строится из имени неудавшегося кандидата: `.restored-1.restored-2` вместо `.restored-2` | TestRestoreUnderTwoOccupiedNamesTakesTheSecondSuffix | 3b |

## 6. Gate подэтапа

Один для 3a…3e, как на этапе 2, и всё внутри контейнера:

```
go build -o trash ./src          # внутри контейнера, на копии дерева
go test ./src/ -count=1          # + вариант с GOFLAGS=-json
gofmt -l src                     # пусто
go vet ./src                     # ноль
bash scripts/gate.sh suite       # gofmt, vet, build, test — и ничего больше
bash scripts/gate.sh           # всем гейтом: suite, test2, corpus, retry, race, …, nfr9,
#                                docrefs, dupecomments, ac15
bash scripts/gate.sh corpus      # 118 кейсов, дрейфа нет: этап 3 не трогает rm
bash scripts/gate.sh race        # new-purge/--purge и --fsck под -race
bash scripts/gate.sh baseline    # без дрейфа
bash scripts/gate.sh portbuild   # amd64, arm64, riscv64, статик
bash scripts/gate.sh hygiene     # ноль объектов вне scratch; корзины — только в scratch
bash scripts/gate.sh mutants     # вне списка: длинный прогон, свой лог, ненулевой код при
                                 # выжившем мутанте (см. отчёт 3a)
```

Подэтап не закрывается, если gate показывает зелёное при несостоявшейся проверке
(`AGENTS.md`, «гейт обязан пасть, если проверка не состоялась»): для root-половины AC-12
это значит «root-тест обязан быть, а не смолчать себе `SKIP`», и шаг это печатает.

## 7. Отчёты подэтапов

### 3a — `--list` (FR-50, FR-51; AC-19)

**Что сделано.** `--list` отвечает; остальные режимные опции по-прежнему отказываются.
Read-only подтверждён не комментарием, а трассой ревьюера (`strace`: только `O_RDONLY`,
ноля `O_CREAT`/`O_WRONLY`/`unlink`/`rename`/`mkdir`/`chmod`), и дополнительно тестом
`TestListIsReadOnly`, который сравнивает отпечаток корзины до и после. Точки входа —
`openTrashDirsReadOnly` и `readIndex`. Колонки FR-50, `--all`, `--fs=<path>`,
`--state=<s>`, `--json`, итоговая строка D-19. Файлы: `src/list.go` (чтение и отбор) и
`src/listprint.go` (два принтера) — разделены по той же причине, что `cli.go` и
`combinations.go`: решение «что показать» и решение «как сказать» меняются по разным
поводам, и NFR-9 в этом месте всё равно заставил бы делить.

**Решения, принятые по ходу (спецификация их не задаёт).**

| # | Место | Решение и почему |
| --- | --- | --- |
| L-1 | FR-51 и колонки | FR-50 называет пять колонок, FR-51 требует пометки. Пометка — скобка в конце строки (` [missing]`, ` [orphan]`), смысл колонок не меняется; `trashed` на каждой строке не печатается (ничего не сообщает), в `--json` состояние есть отдельным полем |
| L-2 | `orphan` и область | У осиротевшего объекта нет исходной директории, поэтому область «что я удалил отсюда» его не содержит; виден через `--all` и по `id`. Фиксирует `TestOrphanIsOutOfTheDefaultScope` |
| L-3 | `orphan` и settled-запись | Запись в `restored`/`purged` **не** считает объект: файл физически в корзине, а журнал говорит об обратном — это `orphan`. То же определение унаследует `--fsck` |
| L-4 | `--fs=<path>` | Путь обязан существовать: `rootOf` выбирает раздел по префиксу-точке монтирования, и `--fs=/nope` молча показал бы корзину `/` с exit 0 |
| L-5 | пустые значения | `--state=` и `--fs=` — опция с пустым значением, а не «опция не задана»: X-25 пустое значение уже отказывает, а «no filter» из `--state=` был бы обратным ответом |
| L-6 | конфликт и отказ этапа | Конфликт **двух режимов** поднят перед отказом этапа (`modeConflictError`): `--list --restore` отвечал «not implemented», отправляя ждать этапа из-за строки, которая останется неверной. Другие сообщения (`--path` без `--restore`) не подняты: они рекламировали бы несобранный режим, что противоречит обещанию `--help` — это поймал `TestHelpSaysWhatIsNotBuiltYet` |
| L-7 | `index.jsonl` | Не объект корзины: иначе `orphan` жил бы в каждой корзине навсегда |
| L-8 | операнд-фильтр без совпадения | `--list nonexistent` — пустой список и exit 0: операнды `--list` не пути, а фильтры (FR-50) |
| L-9 | NFR-8 в `--json` | `id` и `src` печатаются типом `byteString`, а не голой строкой: `encoding/json` подставляет U+FFFD на декодируемый байт, вывод остаётся валидным JSON — ломается `id`, то есть аргумент, с которым зовут `--restore` |
| L-10 | `--fs=<path>` и симлинки | Путь разрешается тем же способом, что и директория операнда в move (`openatDir` + `readlink /proc/self/fd`), а не текстом. Иначе один и тот же аргумент двум режимам даёт разные разделы, а через симлинк на другой раздел список отдаёт **чужую пустую корзину** с exit 0. Побочный плюс: `.` и `..` разрешает ядро, так что отдельного правила им не нужно |
| L-11 | состояние и пометка (D3-1) | `state` — слово журнала, и пометка его не перетирает: запись прерванной операции с пропавшим объектом остаётся `staged` и дополнительно несёт `missing`. `--state=staged` и `--state=missing` выбирают её обе; `--state=error` выбирает запись неудавшегося перемещения (раньше не выбирала ничего) |
| L-12 | errno области | `getcwd` не проглатывается: пустое значение области — не нейтрально, у осиротевшего объекта путь источника пуст, и проглоченная ошибка расширяла список ровно на те объекты, которые правило L-2 оставляет за бортом |
| L-13 | `direntNames` | Тот же guard по длине записи, что у `scanDirents`: запись короче фиксированной части не имеет имени, и срез по `dirent64Name`паниковал бы внутри read-only-списка |
| L-14 | имя с переводом строки | В человек-таблице имя печатается байтами (NFR-8), поэтому такое имя продолжит строку и число записей перестанет совпадать с числом строк. То же делают `ls -l` и `rm -v`; для машины — `--json`, где на объект ровно одна строка. Котирование в таблице сохранило бы строки и изменило байты |
| L-15 | рабочий каталог для `--list` | Берётся из `syscall.Getwd()`, а не из `os.Getwd()`: Go принимает `$PWD` дословно, когда `$PWD` и `.` — один объект, а оболочка, пришедшая через симлинк, оставляет именно это | `src` в журнале и `--fs` после L-10 — разрешённые ядром пути, `$PWD` — текст. Сравнение текста с разрешённым путём даёт пустой список с exit 0 там, где объект есть, и выбирает раздел, на котором стоит симлинк, а не тот, на который он указывает. `getcwd(2)` к тому же отвечает ENOENT на удалённый каталог, поэтому отказ L-12 (M38) сохраняется, а чтение `/proc/self/fd` вернуло бы путь с « (deleted)» на конце — область, которая не совпадает ни с чем |
| L-16 | `src` без directory part | Не паниковать; объект выпадает из области по умолчанию и остаётся доступен через `--all` | FR-41 пишет абсолютные пути, но журнал — файл: его правят руками, переносят с другой машины. Резолвить относительный путь means придумывать за пользователя его рабочий каталог; L-2 уже решает ту же задачу для объекта без пути |
| L-17 | байтовое соглашение `--json` | Описывается в README, а не только в `index.go` | `--json` — машинный вывод, и обратимость внутри программы (тест на `\xe9`) не обязывает внешний декодер знать, что `\u00XX` — это один байт. Без этого README `jq -r .id` молча даёт другие байты Обязательство проверяется не внутренним round-trip'ом, а тестом, который реализует это правило заново поверх стандартного декодера (`TestAC19JsonIdSurvivesTheDocumentedDecoding`): внутренний round-trip кодером и декодером из `index.go` остался бы зелёным и тогда, когда README описывает уже другую эскапировку |
| L-18 | `--fs=<другой раздел>` без операндов | Областью остаётся каталог процесса; список может быть пустым, exit 0 | FR-50 определяет область как «рабочий каталог», а не как «выбранный раздел»: расширять её до всего раздела — значит менять смысл команды, а не чинить её. Отказ здесь был бы правкой по вкусу, а не по спецификации |
| L-19 | объект с улаженной записью | Печатается как orphan: `src "-"`, дата по mtime; записанные путь и дата в этой строке теряются | Разрешать расхождение «запись говорит одно, каталог — другое» обязано `--fsck` (3d), а не списку: список показывает факт, а не чинит журнал. Потеря видна — строка помечена `[orphan]` |
| L-20 | пустой операнд в `--list` | Отказывается (exit 1, stdout пуст) | Пустая строка — подстрока любого `src`, а с первым операндом перестаёт действовать область рабочего каталога: `--list "$FILTER"` при снятой переменной ответил бы про всю корзину там, где спрашивали про текущий каталог. L-5 по той же причине отвергает пустые значения опций; операнд пустеет так же незаметно |
| L-21 | `--state=restored`, `--state=purged` | Принимаются (X-25), ничего не выбирают | Улаженные записи списком не отдаются (L-3), а оставшийся объект — orphan; значение остаётся законным для журнала, и отказ на нём был бы правкой X-25 ради удобства. Симптом зафиксирован тестом `TestListSkipsSettledRecords`, чтобы «чинка» не выглядела починкой |



**Находки живого прогона, которых не видели тесты** (`--fs=/nope` → L-4, пустые значения →
L-5, `--list --restore` → L-6): их нашёл прогон собранных артефактов в контейнере, а не
тесты — тесты были написаны под кодом, который этих веток ещё не имел. После фиксов на
каждый случай есть тест.

**Зелёный тест, который был зелёным по неверной причине.** `TestListNamesSurviveBytes`
писал имя как `"caf\u00e9.txt"`: в исходнике Go это ранка U+00E9, то есть два валидных
UTF-8 байта — проверка NFR-8 отсутствовала при зелёном результате. Настоящий одинокий байт
`\xe9` вскрыл и дефект (JSON писал `\ufffd`, L-9), и то, что проверять надо байты `id`, а
не «парсится ли JSON». Тест переписан; `M36` красным показывает, что он ловит именно это.

**Ревью раунда 1 — FAIL, две major.** L-р1 (`byteString` в JSON) и L-р2 (тест, зелёный по
неверной причине) оказались закрытыми к моменту вердикта: они были найдены и исправлены,
пока ревьюер работал. Шесть minors исправлены: L-р3 (состояние vs пометка → L-11), L-р4
(`--fs` и симлинки → L-10), L-р5 (errno области → L-12), L-р6 (не было ни позитивного
теста `--fs`, ни проверки колонок и итоговой строки → `TestFSSelector*`,
`TestAC19HumanTableAndSummaryLine`, таблица §4 переписана), L-р7 (ложная проверка
`!strings.HasSuffix(errOut, "")`), L-р8 (guard''а не хватало → L-13). Из нот: L-р10
(`free:` считалось только при существующей корзине — теперь это факт о разделе, а не о
корзине), L-р11 (`--help` про `--all` обещал «every filesystem»), L-р12 (тест считал
строки по префиксу даты), L-р13 (отпечаток read-only не включал режимов и `.trash`
сверху), L-р14 (`syscall.Fstatfs` из `list.go` — обёртка переехала в `sys_linux.go`),
L-р15 (`--state=error` не выбирал ничего). L-р9 (перевод строки в имени) принята как есть
и описана в L-14. Разбор — `docs/reviews.md`.

**Тесты.** `src/list_test.go` (область, `--all`, фильтры), `src/listtable_test.go` (форма
человек-вывода: колонки, порядок, сортировка, область как каталог, а не префикс),
`src/listjson_test.go` (машинный вывод: набор полей, значения из журнала, байты в `id`,
`src` и пути корзины), `src/liststates_test.go` (семь состояний журнала против двух пометок,
`error`-запись, повреждённый `src`, пустой операнд), `src/listdamage_test.go` (корзина,
которой нельзя верить: read-only по syscall'ам, отсутствующая и небезопасная корзина,
имена, не являющиеся текстом), `src/listfs_test.go` (выбор раздела, недоступный cwd и `$PWD`,
который не есть рабочий каталог, отказы комбинаций). Фикстуры построены
**перемещением**, не рукописным `index.jsonl`: ручная запись в журнал есть только там, где
тест моделирует повреждение или где фикстуре нужен заданный порядок ids, и идёт через
собственный writer программы, чтобы читатель
проверялся против байтов писателя.

**Матрица.** Мутантов 3a — `M29`, `M33`…`M52`, 21 строка; всего в матрице 78 строк. Прогон
на дереве `de7b4d9ae2a9671e9e88c4225657c119` дал 77/77 убитых, и это число было
перечеркковано правкой теста порядка (дерево меняется — меняется и прогон). Финальный прогон
в контейнере, `src/*.go` md5 ниже, он же в шапке лога и в его конце (прогон не пишет в
репозиторий): **убито 78 из 78, выживших нет, неприменившихся паттернов нет**, hygiene
чистая, exit 0 — `work/gate-mutants-3a.log`.

После разбиения файлов `M37` смотрит в `src/listfs.go`, а `M38` — в `src/sys_linux.go`:
смысл строк не изменился, изменилось место, где живёт код. Три строки (`M37`, `M38`, `M40`)
по дороге были сломаны — паттерн не применялся или мутант не собирался; поймал их не человек,
а только что добавленный ненулевой код возврата прогона («broken: 3» → exit 1). Тот же
контроль поймал `M51` уже на финальном дереве: замещение `if false { … }` убирает единственное
использование переменной цикла, и мутант не собирался — строка, закрывающая L-20, измеряла бы
пустоту. Цифры предыдущего прогона (68 строк на дереве `98a9559406bbdd77991be7a9601c0b1f`,
68/68) относятся к тому дереву и перечёркнуты этим прогоном: правка теста сортировки тоже
меняет дерево, а матрица проверяет именно его.

**Раунд 3 ревью — FAIL, и major его была у самой поверхности.** `--json` печатал путь корзины
простой строкой: `id` и `src` после раунда 1 экранировались как байты, а третье поле пути —
нет, и на разделе с не-UTF-8 именем `trash` приезжал с U+FFFD. Пропустили его дважды не
случайно: все фикстуры живут под `t.TempDir()`, то есть под ASCII, — до поля нельзя было
дотянуться тестом. Сейчас байт кладётся в имя самого раздела, а мутант `M50` возвращает
гобую строку. Ровно та же причина («ASCII-фикстура не видит байтов») стояла за major
раунда 1: тест на байты бессилен ровно до тех пор, пока байт не попадёт в *путь*, а не в
имя файла внутри него.

Второй minor того же раунда дороже, чем выглядит: правка, заявленная в рецензии раунда 2
исправленной, в дереве не оказалась. Рецензия, которой следующий агент верит на слово,
становится частью дерева — поэтому в отчётах ниже правки помечаются не «исправлено», а
тем, что их закрывает: тестом или строкой матрицы.

Третий minor — семь правок продукта, оставлявших набор зелёным (сортировка, равенство
области вместо префикса, ветка корня в `dirPartOf`, колонка даты, дата orphan'а,
`error` без `missing`, `--state=error`). Продукт во всех семи случаях был прав, то есть
правила держались на привычке кода, а не на проверке; каждая из них теперь мутант
(`M43`…`M49`). Из них же выросла и практика: проверять не «тест красный на мутанте», а
«фикстура не сравнивает список сам с собой» (`TestAC19OrdersEntriesBytewise` прямо
падает, если порядок создания совпал с порядком сортировки).

**Раунд 2 ревью — FAIL, и major того же класса, что закрытый в раунде 1.** `--fs` после L-10
разрешается ядром, а рабочий каталог для области и для выбора раздела по умолчанию брался из
`os.Getwd()` — который принимает `$PWD` дословно, когда `$PWD` и `.` это один объект.
Оболочка, пришедшая через симлинк, даёт ровно эту пару: список отвечает `0 entries` с exit 0
там, где объект есть, и выбирает раздел, где симлинк стоит, а не куда он ведёт. Закрыто L-15
(`syscall.Getwd`), тестом с `t.Setenv("PWD", …)` (без этой строки фикстура — не тот случай, и
тест зелёный против сломанного кода: проверено на копии дерева), мутантом `M40`. Остальные
находки того же раунда: паника в `dirPartOf` на относительном `src` (L-16, `M41`), шесть
полей D3-8, пропавших из `--json` (`M42`), байтовое соглашение, не описанное там, где его
читают (L-17), и четыре notes, записанные как L-18, L-19 и работа 3b/3d в §8.

**Проверки.** `bash scripts/gate.sh gate` в контейнере — зелёный (suite, test2, corpus,
retry, race, baseline, portbuild, docrefs, dupecomments, nfr9, ac15), hygiene чистая;
`nfr9` — ни одного файла > 500 строк; `docrefs` — все ссылки разрешаются (note — только про
файлы, ещё не попавшие в HEAD); `corpus`/`baseline` — без дрейфа (этап 3 не трогает `rm`).

**Два изменения в самом гейте, из этого же подэтапа.** Первое — по существу: `mutants.py`
никогда не возвращал ненулевой код, поэтому `gate.sh mutants` был зелёным и с выжившим
мутантом, и со строкой, чей паттерн не применился, и с деревом, которое сменилось посреди
proгона. Теперь бегунья сводит прогон к `sys.exit(1)` с перечислением причин (выжившие,
неприменимые паттерны, пустой список, разъехавшиеся хеши), и это проверено в обе стороны:
`gate.sh mutants M99-no-such-row` → `matrix failure: no row matched, so nothing was tested`,
exit 1. Второе — `scripts/dupecomments.sh` как шаг `dupecomments` внутри `gate` (в `suite` его нет — `suite`
это gofmt/vet/build/test): правка
ради находки оставила в `list.go` один и тот же doc-комментарий дважды, и ни `gofmt`, ни
`vet`, ни тесты этого не видят; шаг ищет окно из трёх строк комментария, встречающееся в
файле дважды, — на внедрённом дубле он падает, на чистом дереве молчит.

**Инцендент с документом (к продукту отношения не имеет).** Правкой на Python из
`docs/reviews.md` был срезан весь файл: `s.index("### Раунд 2")` нашёл первое вхождение
(секция этапа 0), а не нужное, — 2052 строки стали 29. Файл восстановлен из HEAD, запись 3a
переписана. Это та же категория ошибки, о которой `AGENTS.md` говорит применительно к
`rm`: «найти и заменить» без проверки числа вхождений — разрушающая операция, и она
одинаково хорошо режет файлы, домашние каталоги и корзины.

**Incidental.** `TestReadMountTableReal` на хосте падал на `EACCES` у чужих монтирований
(`overlay2/.../merged`, `/run/docker/netns/...`) — тест принимал «нет прав» за «парсер
выдумал путь». В контейнере этого случая нет; проверка существования сохранена как
`ENOENT`, `EACCES` логируется и пропускается.

### 3b — `--restore` (FR-52, FR-53, FR-54; AC-20)

**Что сделано.** Первый режим, который создаёт объект по пути, прочитанному из журнала. Круг
замкнут: перемещение → `--restore <id>` → объект на месте с исходными mode/mtime, в журнале
`restored` с исходным `src` и новым `utc` (§3b, AC-20). Работают селекторы `id`,
`--restore=<id>`, `--path=<orig>`, `--all`; отказывают занятая цель (FR-53, с `-f` —
`<basename>.restored-<N>`), отсутствующий родитель, `--to` без каталога и `--to` внутри
корзины, записи `staged`/`error`/улаженные/с незнакомым состоянием, записи с пустым и с
относительным `src`, `id` `.`/`..` (отказ на уровне читателя журнала). Успех молчит, ошибки
именуют id, код возврата — D3-17.

**Разделение файлов.** `src/restore.go` — выбор и сообщения (read-only), `src/restoreops.go` —
одна запись = один `renameNoReplace` между двумя открытыми дескрипторами. Всё, что может
что-то положить куда-то, живёт во втором файле и помещается в экран; `deletionAllowed`
остался пустым, новых обёрток над системными вызовами не появилось: `--restore` работает
существующими (`renameNoReplace`, `openatDir`, `fsyncFD`, `openIndex`).

**Что режим не делает, и почему это записано, а не молчит.** Не chmod-ит по записи (D3-19):
`rename` возвращает тот же inode, поэтому mode и mtime приходят сами, а журнал — файл,
который правят руками; поля mtime в журнале нет вовсе (FR-41 пишет `utc` — время удаления).
Не создаёт ни корзины, ни каталогов цели. Не восстанавливает владельца.

**Тесты.** `src/restore_test.go` (круг и отказ цели, машинный `id` из `--list --json` как
вход `--restore`), `src/restoreto_test.go` (`--to`), `src/restoresel_test.go` (селекторы и
перечитывание под блокировкой), `src/restoredamage_test.go` (журнал, написанный руками —
единственный слой, где он написан руками, и единственная причина это делать),
`src/restorebasket_test.go` (корзина как место назначения: `src` внутри корзины — своей и
чужой). Фикстуры 3a переиспользованы: корзина собирается перемещением, а не файлом. Одна
правка в фикстурную привычку: `runFrom` оставляет процесс там, куда он его поставил, а 3b
удаляет каталоги — отсюда `parkAt`.

**Матрица.** Новые строки `M53`…`M74` (22), всего **100**: **убито 100 из 100, выживших
нет, неприменившихся паттернов нет**, hygiene чистая, `repo src/*.go md5 after` совпал с
`before` (`627b703d21f44a993676bd8d43403977`) — раннер не писал в репозиторий. Прогон
08:41–09:15 2026-12-05, лог `work/gate-mutants-3b.log`. Про лог стоит знать: он
**восстановлен из journald**, потому что перенаправленный stdout `docker run` дописал в
файл 5 строк в 08:43 и замолчал, хотя прогон штатно дошёл до конца (демон писал stdout
контейнера в syslog, оттуда и вытащено 113 строк с полной сводкой). Это не мелочь и для
следующего прогона, и для доверия к логам: артефакт длинного шага не должен зависеть от
хостового потока — разбор и что менять в `docs/gate-speedup.md`, пункт (а).

Четыре строки по дороге были сломаны и пойманы тем же контролем,
что и в 3a: `M63` не нашёл паттерн (между строк влез комментарий), `M68` не собирался
(`if false { … }` оставила неиспользуемую карту), `M61` сначала выжил — тест не различал
«префикс» и «целый компонент», и в фикстуру пришлось добавить соседа `one.txt.bak`, путь
которого *начинается* с селектора; `M58` после правки major перестал находить паттерн
(функция `insideBasket` ушла, правило переехало в `destinationInBasket`) и был переведён
на новое место без смены смысла.

**Чем закрыт.** Ревью: раунд 1 FAIL (major — цель из `src` записи не проверялась на
«внутри корзины»; minors — снимок до `flock` и устаревший D3-2), раунд 2 PASS; журнал —
`docs/reviews.md`. Коммит `400cb3b`, тег `stage-3b` (2026-12-05).

**Gate 3b** (`bash scripts/gate.sh gate`, контейнер) на том же дереве: suite, test2, race,
corpus, retry, baseline, portbuild, docrefs, dupecomments, nfr9, ac15, disk — «every step
passed»; retry — PASS (окно коллизий живое).

**Хвост, найденный по дороге и не тронутый здесь:** форма `--opt значение` с пробелом
парсером не поддерживается (`--to /tmp/z`), и это касается не только `--to` — см. §8.

## 8. Хвосты, которые этап 3 обязан закрыть

- **Предупреждать ли на fallback из испорченной таблицы монтирований.** `parseMountinfo`
  отвечает ошибкой, FR-20 определяет fallback на device-правило, и сегодня он тихий: и
  список, и перемещение выбирают корень, который называет device-правило, и молчат.
  Комментарий в `src/mountinfo.go` это теперь описывает как есть (раньше он обещал
  обратное). Строка в stderr меняет вывод всех команд, включая `rm`-путь, и попадает в
  корпус AC-3, — решение принимается не внутри `--list` и, если его принимать, вместе с
  кейсом в корпус. Цена вопроса уже измерена: прогон раунда 4 дважды уходил на fallback из-за
 синтетической таблицы с пустым mount point, и один раз настоящая команда `trash -r`
  унесла объект в `/tmp/.trash` на хосте (объект возвращён, каталоги удалены). Тихий
  fallback — это не только чужой текст в выводе: он выбирает чужую корзину.
- **Закрыто в 3b: `id` с `..` внутри не доберётся до `renameat2`.** Читатель журнала отвергал
  `id` с `/`, но пропускал `.` и `..`; для `--list` это было безвредно (поиск по карте), а с
  3b `id` стал компонентом пути. Закрыто на входе — в читателе (`usableObjectID`), а не в
  каждом потребителе: D3-13, тесты `TestIndexRefusesADotAsAnID`, `TestRestoreRefusesADotAsAnID`,
  мутант `M64`.
- **Запись с буквальным `state:"missing"` станет достижимой в 3d.** Сейчас это состояние
  никто не пишет, поэтому `liveRecord` его не считает живым, а объект с такой записью
  печатается orphan'ом и не выбирается `--state=missing` (он фильтрует по пометке). Когда
  `--fsck` начнёт писать `missing`, определение наследуется оттуда, и ветка обязана быть
  закрытой тестом в том же подэтапе.

- **Список не знает, что делать с состоянием, которого не знает (работа 3d).** `liveRecord`
  — это список разрешённых `{staged, trashed, error}`; запись с `state:""`, `state:"replaced"`,
  без поля `state` попадает в ту же ветку, что `restored`/`purged`, и объект печатается как
  `[orphan]`, а записанные `src` и дата исчезают из строки (в `--json` — `state:"orphan"`,
  `orphan:true`, `src:""`). L-3 описывает это решение только для *улаженных* состояний.
  Хвост про буквальный `state:"missing"` расширяется на «любое незнакомое состояние»:
  определение принадлежит `--fsck`, а `--list` обязан хотя бы не выдавать такой объект за
  orphan, пока журнал называет источник.
- **Закрыто в 3b: относительный `src` — цель записи, а не безвредная строка.** Для `--list`
  такая запись (L-16) безвредна ровно потому, что список ничего не создаёт; для `--restore`
  она означала бы цель, разрешаемую относительно рабочего каталога. Закрыто отказом D3-12
  (`recorded source is not an absolute path (use --to)`), и отдельно — записью с пустым `src`
  (D3-10); `--to` поверх относительного пути берёт из записи только имя.
- **Значение опции только через `=` (работа 3f, вне 3b).** `--to /tmp/z` с пробелом не
  работает: парсер принимает значение формой `--to=/tmp/z`, а после `--to` без `=` следующий
  аргумент становится операндом. Отказ при этом громкий — `option '--to' requires an argument`,
  exit 1, — и то же касается `--fs`/`--state` (так это живёт с 3a). Против `rm` это расхождение
  (GNU getopt_long принимает и форму с пробелом, `rm --interactive always` работает): в README
  оно описано как правило пользования, а в §11 как X-row — нет. Это правка спецификации, а не
  кода: либо строка в §11, либо парсер с обеими формами — отдельным подэтапом с тестами на
  все опции с значением. Срок — gate этапа 3: §11 — обязательный реестр отличий от `rm`, и
  отличие, живущее только в README и в этом списке, доживёт до релиза как «отличия нет».
  В 3b не правилось, потому что правка затронула бы уже закрытые
  `--fs`/`--state` и их тесты.
- **Ненормализованный `src` (`.` и `..` внутри пути) honour'ится как есть (заметка ревью
  3b, работать не требуется).** Запись вида `/work/x/../landed.txt` — запись, которую
  программа сама не пишет (перемещение разрешает путь до того, как он попадёт в журнал), и
  `--restore` отдаёт её ядру: объект приземляется в однозначное место, ничего не выдумывается.
  Побочный эффект, о котором стоит помнить: неканонический `src` никогда не совпадёт с
  разрешённым значением `--path`, так что после восстановления такой объект для `--path`
  невидим. Правка «канонизировать src при чтении» хуже: она молча меняет смысл записи, а
  D3-12 уже решил, что повреждением считается относительный путь, а не неубранная точка.
- **Итоговая сумма считает журналом, а не удалением (работа 3c).** `<size> bytes` — сумма по
  строкам списка, и строки `[missing]` в неё входят: размер взят из записи об объекте,
  которого в корзине уже нет. Для подтверждения `--purge` (D3-3: «сколько объектов и сколько
  байтов») число обязано считаться по объектам, которые будут удалены, — иначе confirmation
  обещает освободить байты, которых уже нет.
- **`err` в журнале — обычная строка, и байта она не переживёт (работа 3d/3e).** Три пути
  (`id`, `src`, `trash`) пишутся `byteString`-ами, `Err` — простой `string`: байт, оказавшийся
  там (рукописная правка журнала сегодня, имя операнда — завтра), приезжает в `--json` как
  U+FFFD. Сегодня туда пишется только текст errno, то есть ASCII, и README не врёт. Если 3d
  или 3e положат в причину имя, поле обязано стать `byteString` — вместе с абзацем README о
  том, какие поля возвращаются байт-в-байт.
- **Объект «имя внутри имени», описанный `error`-записью, показан записью и не показан
  orphan'ом (работа 3d).** Два факта против одного объекта — это противоречие журнала, а
  владелец противоречий — `--fsck`; зафиксировано здесь, чтобы 3d не «починил» вывод
  `--list` задним числом, изменив ответ без правки спецификации.
- **Ревью правки охранки M13** (открыто с 2d): она трогает тест этапа 1, и по `AGENTS.md`
  чужую правку проверяет отдельный субагент. 3c всё равно правит guard — ревью делается
  одно на обе правки, чтобы охранку не разбирали дважды по кусочкам.
- **Половина NFR-2 «< 20 мс на 1 операнд»** не измеряется ничем (заметка ревью 2f).
  Место — 3f, рядом с `disk`-шагом, который уже умеет мерить `fsync` на реальном диске.
- **`/tmp/.trash` на хосте** и корзины, оставленные ручными прогонами 2f, — состояние
  окружения (`docs/handoff.md` §3), а не свойство репозитория: `/tmp` — tmpfs, и перезагрузка
  его обнулила. Это не «принятое навсегда»: проверять наличие чужих корзин перед прогонами 3b,
  где команды пишут. В контейнере гейта их не видно, руками на хосте они не правятся.
