# `trash` — функциональный аналог `rm`, перемещающий файлы в `.trash` в корне раздела

- **Status:** Approved
- **Clarification mode:** Standard
- **Date / revision:** 2026-11-27, rev.12. История правок — в таблице §17 (rev.3…rev.12);
  идентификаторы FR/NFR/AC стабильны, правка меняется ревизией формулировки.
- **Платформа:** Linux (amd64/arm64); референс поведения — GNU coreutils `rm` 9.11, исходники в `work/coreutils` @ `f73b4c9e7202a5af082e2a44729db04df3e803b9` (gitignored)
- **Идентификаторы требований (FR/NFR/AC/D/A/Q) стабильны:** правки вносятся ревизией формулировки, а не перенумерацией.

---

## 1. Контекст и цель

`rm` безвозвратно выполняет `unlink`. Нужна замена, сохраняющая данные: объект перемещается в корзину `.trash` в корне того раздела (файловой системы), где он находится, с временным префиксом в имени и журналом метаданных, позволяющим вернуть файл на место.

**Наблюдаемый результат:** `trash [OPTION]... [FILE]...` принимает те же опции и операнды, что `rm`, возвращает те же коды возврата, но вместо unlink выполняет `rename` в
`<root-раздела>/.trash/<uid>/<YYMMDDHHMMSS>-<имя>` и записывает запись в `<root>/.trash/<uid>/index.jsonl`. Ни при какой ошибке файл не удаляется.

## 2. Пользователи и сценарии

- **Акторы:** интерактивный пользователь (TTY), скрипты (`-f`, `--json`, `--dry-run`), root-оператор (`--init`, разделы с root-овым корнем).
- **S1:** `trash report.pdf` → файл в `/home/.trash/1000/251127094112-report.pdf`; в `index.jsonl` — запись с исходным путём; stdout: `trashed 'report.pdf' -> '/home/.trash/1000/251127094112-report.pdf'`.
- **S2:** скрипт: `trash -f a b c` — несуществующие игнорируются, exit 0.
- **S3:** `trash -r build/` — каталог переносится целиком одной операцией `rename`.
- **S4:** `trash --list` — записи, удалённые из текущей директории; `trash --restore <id>` — возврат.
- **S5:** нет прав на `.trash` в корне раздела → ошибка, файл на месте, exit 1.
- **S6:** root инициализирует корзину на новом разделе: `trash --init /srv/data`.

## 3. Область

### В области
- Полная CLI-совместимость с GNU `rm` по опциям, операндам, `--`, кодам возврата, текстам сообщений, правилам котирования имён.
- Определение корня раздела через `/proc/self/mountinfo`; создание и проверка безопасности `.trash`; изоляция по uid.
- Уникализация имён, UTC-префикс, JSONL-индекс с `flock`, двухфазное журналирование.
- Расширения: `--list`, `--restore`, `--purge`, `--fsck`, `--init`, `--dry-run`, `--allow-mounted-subtrees`, `--fail-fast`.
- Тесты (unit + интеграционные + паритет с `rm`), README, man-страница с разделом «Отличия от rm».

### Вне области
- Любое реальное удаление как основной режим; shred/безвозвратное стирание.
- Fallback-корзины (XDG `~/.local/share/Trash`, другой раздел, `copy` при `EXDEV`) — **запрещены** (D-2).
- Совместимость с XDG `.trashinfo` (Thunar/Nautilus) — отклонено (D-12).
- Автоматическая очистка (systemd timer/cron), квоты, GUI, восстановление SELinux-атрибутов, не-Linux ОС, упаковка/установка в систему (nix-пакет).
- Интерактивный TUI-селектор при `--restore`.
- Позиционные подкоманды вида `trash list` — отклонено (D-22), см. FR-1/FR-2.

## 4. Функциональные требования

### 4.1 CLI: совместимость с `rm`

- **FR-1:** Базовый синтаксис `trash [OPTION]... [FILE]...` — **в точности** грамматика `rm`, без позиционных подкоманд. Режим операции выбирается исключительно длинными опциями: `--list`, `--restore`, `--purge`, `--fsck`, `--init` (не более одной за вызов).
- **FR-2:** Контракт `rm` сохраняется полностью: ни один корректный argv `rm` не содержит перечисленные режимные опции (`rm` отвергает их как `unrecognized option`), поэтому конфликтов с именами файлов нет. Операнд, начинающийся с `-`, экранируется через `--` или `./` — как в `rm`.
- **FR-2a:** Две и более режимные опции одновременно → `trash: option --restore cannot be combined with --list`, exit 1.
- **FR-2b:** Режимные опции отвергают опции поведения удаления (rev.4: список закрытый, реализация обязана совпадать с ним): `-r|-R|--recursive`, `-d|--dir`, `-i`, `-I`, `--interactive`, `--one-file-system`, `--allow-mounted-subtrees`, `--fail-fast`, `--dry-run`. Формат: `trash: option --restore cannot be combined with -r`, exit 1.
  `-f` разрешена только с `--remove`(по умолчанию), `--restore`, `--purge`, `--init`; `-v` — только с удалением и `--init`; иначе та же форма ошибки (`option -f cannot be combined with --list`).
  Опции-селекторы требуют своего режима: `--json|--fs|--state` → `--list`; `--path|--to` → `--restore`; `--older-than` → `--purge`; `--compact` → `--fsck`; `--all` → `--list|--restore|--purge`. Без режима: `trash: option --json requires --list` и т.п., exit 1.
- **FR-2c:** `--all` без `--list|--restore|--purge` → ошибка использования, exit 1.
- **FR-2d:** Все режимные опции и `--dry-run`/`--allow-mounted-subtrees`/`--fail-fast` — расширения; в `--help` и man-странице выводятся отдельным блоком `EXTENSIONS (not part of rm)`.
- **FR-3:** Поддерживаются: `-f|--force`, `-i`, `-I`, `--interactive[=WHEN]` (WHEN ∈ `never|no|none|once|always|yes`; без WHEN — `always`), `-r|-R|--recursive`, `-d|--dir`, `-v|--verbose`, `--one-file-system`, `--preserve-root[=all]`, `--no-preserve-root`, `--help`, `--version`, terminator `--`, группировка коротких опций (`-rf`), повторяющиеся опции (последняя значима: `-f -i` → спрашиваем и `ignore_missing_files` сброшен; `-i -f` → не спрашиваем и отсутствующие игнорируются).
- **FR-4:** Защита `/`:
  - `--preserve-root` (по умолчанию) + `-r`: если операнд разрешается в `/` (сравнение `st_dev`/`st_ino` с `/`) → `trash: it is dangerous to operate recursively on '<arg>'` (для операнда не буквально `/` добавляется `(same as '/')`), затем `trash: use --no-preserve-root to override this failsafe`, exit 1.
  - `--no-preserve-root` принимается, но **не имеет эффекта** (D-13): переместить `/` невозможно. Сокращение запрещено: `trash: you may not abbreviate the --no-preserve-root option`, exit 1.
  - `--preserve-root=all`: операнд на устройстве, отличном от устройства его родителя → `trash: skipping '<arg>', since it's on a different device` + `trash: and --preserve-root=all is in effect`, операнд отклоняется, exit 1 (в GNU это warning+skip — см. §11).
  - `--preserve-root=<прочее>` → `trash: unrecognized --preserve-root argument: <x>`, exit 1.
- **FR-5:** Операнд с последним компонентом `.` или `..` (`.`, `..`, `dir/.`, `a/..`) отклоняется: `trash: refusing to remove '.' or '..' directory: skipping '<arg>'`, exit 1.
- **FR-6:** Диагностика в stderr с префиксом `trash: `; системные ошибки: `trash: cannot move '<arg>': <strerror>`. Имена котируются по алгоритму GNU shell-quote (FR-10). `--help` и `--version` → stdout, exit 0.
- **FR-7:** Ошибки разбора: `trash: unrecognized option '--bogus'` / `trash: invalid option -- 'n'` + `Try 'trash --help' for more information.`, exit 1. Перед выводом usage выполняется `diagnose_leading_hyphen`: если среди аргументов есть `-xxx`, соответствующий существующему файлу → `Try 'trash ./-xxx' to remove the file '-xxx'.` Операндов нет и нет `-f` → `trash: missing operand` + строка try-help, exit 1.
- **FR-8:** `-f`: `ignore_missing_files` подавляет ошибку при errno ∈ {`ENOENT`, `ENOTDIR`, `EILSEQ`, `EINVAL`}, а также при `EROFS`, если объект действительно отсутствует (`remove.c:346-350`, `remove.c:405-414`). `-f` не подавляет прочие ошибки (`Is a directory` остаётся ошибкой) и отключает промпты.
- **FR-9:** Операнд-каталог без `-r|-d`: `trash: cannot move 'd': Is a directory`, exit 1. `-d` для непустого каталога → `Directory not empty`. `-d` для пустого каталога — успешное перемещение. `-r` перемещает каталог со всем содержимым.
- **FR-10:** Котирование имён в `-v` и сообщениях — GNU shell-escape: `'...'`, внутренний `'` как `'\''`, управляющие символы как `$'\n'` (референс: `removed 'a'$'\n''b'`). Детали, зафиксированные корпусом: форма `"..."` выбирается, если имя содержит `'` и все его байты безопасны внутри двойных кавычек (`#` и `~` — только в позиции 0); при наличии не printable-байта имя рендерится одним single-quoted сегментом, закрываемым вокруг каждого `$'...'`, а одиночная кавычка выносится как backslash-quote вне кавычек (из-за чего имя, начинающееся с не printable-байта, получает пустой ведущий сегмент).
- **FR-11:** `-v` → stdout, одна строка на верхнеуровневый перемещённый операнд: `trashed '<arg>' -> '<absolute trash path>'` (D-14: для `-r`-дерева одна строка).
- **FR-12:** Промпты пишутся в **stderr**, ответ читается из stdin (`remove.c:264-321`). Первый символ ответа `y`/`Y` = согласие; всё остальное, включая EOF, = отказ. Тексты:
  - `trash: remove %s %s? ` / `trash: remove write-protected %s %s? `, где `%s` — тип объекта: `regular file`, `regular empty file`, `directory`, `symbolic link`, `fifo`, `socket`, `character special file`, `block special file`;
  - `trash: descend into directory %s? `, `trash: descend into write-protected directory %s? ` (для каталогов при `-r`);
  - `trash: attempt removal of inaccessible directory %s? `;
  - `-I`: `trash: remove N argument(s) recursively? ` (при `-r`) или `trash: remove N argument(s)? `, где N — число операндов.
  - В `trash` формулировки сохраняют структуру GNU; слово `remove` допустимо заменить на `move ... to trash` (A-2).
- **FR-13:** Логика вопросов (parity с `remove.c:212-218`):
  - `--interactive=never`/`-f` → вопросов нет;
  - иначе вопрос задаётся, если объект **write-protected** (`faccessat(AT_EACCESS, W_OK)` даёт `EACCES`) **и** stdin — TTY, либо если включён режим `always` (`-i`);
  - симлинки не считаются write-protected (вопрос только в режиме `always`);
  - root (`can_write_any_file`) write-protected-вопросов не получает;
  - каталог без `-r|-d` → вместо вопроса ошибка `Is a directory`.
  - Отказ: объект не перемещается; сам отказ **не** делает exit-код ошибочным. Отказ на вопросе `-I` завершает вызов с exit 0, операнды не обрабатываются.
- **FR-14:** `-I` / `--interactive=once` — один вопрос, если операндов > 3 **или** задан `-r`. `--interactive=always` ≡ `-i`.
- **FR-15:** `--one-file-system` принимается. Защиту от чужих ФС обеспечивает политика FR-29, поэтому опция является совместимым псевдонимом политики и добавляет в сообщение об ошибке пометку `(implied by --one-file-system)`. Отличие от GNU (warning + частичный skip, exit 0) описано в §11.

### 4.2 Корень раздела и `.trash`

- **FR-20:** Корень раздела для операнда = самый длинный mount point из `/proc/self/mountinfo`, являющийся префиксом абсолютного пути, в котором разрешены симлинки в части директории (последний компонент не разрешается). Путь подаётся каноническим (без `.`, `..` и пустых компонентов); неканонический путь — ошибка, а не «попытка сопоставления»: текстовое сравнение пути с `..` выбирает другой раздел, а это корзина не на том разделе. При наложении монтирований на один путь берётся последнее по порядку в mountinfo — оно видимое. Fallback при недоступности mountinfo: подъём вверх по `..` до смены `st_dev`.
- **FR-21:** Перед перемещением проверяется совпадение `st_dev` объекта и найденного корня; расхождение → `trash: cannot move '<arg>': cross-device trash destination`, объект не трогается.
- **FR-22:** Операнды на псевдо-ФС отклоняются: `proc`, `sysfs`, `devtmpfs`, `cgroup2`, `cgroup`, `pstore`, `securityfs`, `efivarfs`, `bpf`, `tracefs`, `debugfs`, `configfs`, `mqueue`, `fusectl`, `autofs`, `binfmt_misc`, `ramfs`. Признак — имя ФС из `/proc/self/mountinfo` (первичный источник), `f_type` из `statfs(2)` — fallback для пути FR-20, когда mountinfo недоступен: измерено на Linux 6.18.42, что `devtmpfs` сообщает `TMPFS_MAGIC` (0x1021994), так что по одному только `f_type` он неотличим от разрешённого `tmpfs`. Сообщение: `trash: cannot move '<arg>': pseudo filesystem '<type>' is not supported`. `tmpfs` считается обычной ФС (корзина в RAM допустима, с предупреждением по A-4).
  Ограничения проверки зафиксированы явно: (а) в fallback-режиме без mountinfo `devtmpfs` неотличим от `tmpfs` и потому разрешается — это известное ограничение, а не отличие от `rm`; (б) список закрытый, поэтому `devpts`, `hugetlbfs`, `nsfs`, `fuse`, `overlay` считаются обычными ФС и корзину принять могут.
  Имена ФС и магические номера, использованные в реализации, зафиксированы в `src/fstype.go` с пометкой источника (замер на машине разработки / `<linux/magic.h>`), и сверяются с живой системой тестом `TestPseudoFSMagicsMatchLiveMounts`.
- **FR-23:** Операнд, являющийся корнем раздела, отклоняется: `trash: cannot move '<arg>': filesystem root` (иначе `.trash` оказался бы внутри перемещаемого дерева → `EINVAL`).
- **FR-24:** Операнд, расположенный внутри корзины (компонент пути `.trash` или путь внутри `<root>/.trash`), отклоняется: `trash: cannot move '<arg>': already in a trash directory`. Операнд `.trash` отклоняется всегда.
- **FR-25:** `.trash` создаётся при первом использовании: `mode 1777`, владелец `root` (для uid 0) либо текущий uid. Каталоги пользователей: `.trash/<uid>/`, `mode 0700`, владелец = uid. `index.jsonl`: `mode 0600`. Права выставляются явно (`mkdir` + `fchmod`), независимо от `umask`.
- **FR-26:** Проверки безопасности существующей `.trash`: это каталог (не симлинк); владелец — root или текущий uid; не world-writable без `S_ISVTX`. `.trash/<uid>`: владелец = uid, `mode 0700`, не симлинк. Любое несоответствие → `trash: unsafe trash directory '<path>': unexpected owner or mode`, объект не трогается.
- **FR-27:** Все операции внутри `.trash` выполняются dirfd-относительно (`openat` с `O_DIRECTORY|O_NOFOLLOW`, `renameat2`, `mkdirat`, `unlinkat`) — без `chdir` и без следования симлинкам внутри корзины (по образцу `fts_cwd_fd` в `rm`).
- **FR-28:** Ошибка создания `.trash` сопровождается подсказкой: `trash: cannot create '/.trash': permission denied (create it as root: trash --init /)`.
- **FR-29 (Q-1 — решено «отклонять»):** Если `/proc/self/mountinfo` содержит mount point строго внутри операнда, перемещение отклоняется: `trash: cannot move '<arg>': contains mounted directory '<sub>' (use --allow-mounted-subtrees)`, exit 1. С `--allow-mounted-subtrees` перемещение разрешается, и в stderr добавляется предупреждение `trash: warning: '<sub>' will travel with '<arg>'` (риск D-23). Проверка — сопоставление путей монтирования с разрешённым путём операнда, без обхода поддеревьев (NFR-2).

### 4.3 Перемещение

- **FR-30:** Операция = одна атомарная `renameat2(RENAME_NOREPLACE)`. `copy` при `EXDEV` запрещён; `unlink` вне `--purge`/`--fsck` запрещён.
- **FR-31:** Имя в корзине: `YYMMDDHHMMSS-<basename>` (UTC). Усечение начинается, когда полная длина превысила бы `L − 2R`, где `L` — лимит имени целевой ФС (`f_namelen`, обычно 255), `R = 5` — резерв под счётчик из FR-32 (rev.7: усечение раньше `L`, иначе полное имя в 250 байт плюс `-9999` не поместилось бы в `L`). При усечении сохраняется префикс basename, добавляется `-<8 hex>` (дайджест полного basename: первые 4 байта SHA-256, нижний регистр — rev.9, чтобы текст не расходился с реализацией), и итог ≤ `L − 2R`. Имена 246–255 байт усекаются, хотя формально помещаются в `L`: это осознанно, чтобы любое имя оставалось пригодным для суффикса. Имя не может начинаться с `-` и не содержит `/`; пустое имя и `.`/`..` — ошибка вызывающего кода (движок передаёт последний компонент пути).
- **FR-32:** Коллизия имени: перебор суффиксов `-1`, `-2`, … (до 9999). Выбор имени атомарен через `RENAME_NOREPLACE`; при `EOPNOTSUPP` — fallback с предсозданием заглушки (окно гонки задокументировано).
- **FR-33:** Симлинк перемещается как симлинк (не разрешается; висячие симлинки обрабатываются). `fifo`/`socket`/`chardev`/`blockdev` перемещаются, если ФС поддерживает; на `vfat`/`exfat` — ошибка ОС.
- **FR-34:** Hard link с `nlink>1` перемещается без предупреждения; остальные ссылки остаются на месте (D-17).
- **FR-35:** `-r` перемещает дерево одной `rename`; обход поддеревьев не выполняется. Исключения: FR-29/`--one-file-system` (через mountinfo, без обхода), `--preserve-root=all`, режимные операции `--list|--restore|--purge|--fsck`.
- **FR-36:** Ошибка на одном операнде не отменяет обработку остальных; итоговый exit 1. `--fail-fast`: остановка на первой ошибке, последующие операнды не обрабатываются.
- **FR-37:** SIGINT/SIGTERM: текущая `rename` не прерывается (атомарна), последующие операнды не обрабатываются, exit 130.
- **FR-38:** `--dry-run`: выполняются все проверки и выбор имени, в stderr выводятся строки `trash: (dry-run) '<arg>' -> '<planned path>'`, файловых изменений нет, exit 0 (1 — если обнаружены ошибки).

### 4.4 Индекс

- **FR-40:** `<trash>/<uid>/index.jsonl`, append-only JSONL (1 объект на строку, `\n`), `mode 0600`. Читатели игнорируют неизвестные поля.
- **FR-41:** Поля: `v`(=1), `id` (имя в корзине), `src` (абсолютный путь оригинала: директория разрешена до реального пути, последний компонент — как задан), `state` (`staged|trashed|restored|purged|missing|error`), `utc` (RFC 3339 с `Z`), `uid`, `gid`, `mode` (октальная строка), `type`, `size`, `dev`, `ino`, `nlink`, `err` (опционально).
- **FR-42:** Двухфазность (D-10): `append(state=staged)` + `fsync` → `rename` → `append(state=trashed)`, либо `state=error` с `err`. Падение между фазами не теряет данные: запись остаётся с `staged` и полным `src`.
- **FR-43:** Все записи в индекс сериализуются `flock(LOCK_EX)`; параллельные вызовы не теряют записей и не создают коллизий имён.
- **FR-44:** Логическое состояние `id` = последняя запись с этим `id`. Нераспарсившаяся строка пропускается с `trash: index: skipping malformed line <N>` в stderr и не блокирует работу.
- **FR-45:** Компакция индекса (`tmp` + `fsync` + `rename` + `fsync` dir под `flock`) — только в `--fsck --compact` (D-18).

### 4.5 Режимные опции (расширения)

- **FR-50:** `--list`. Операнды — необязательные фильтры (точное `id` или подстрока `src`). Без операндов: записи, у которых исходная директория равна cwd. Опции: `--all` (все записи корзины раздела cwd), `--fs=<path>` (раздел от другого пути), `--state=<s>`, `--json`. Human-вывод: колонки `ID  DATE(UTC)  TYPE  SIZE  SOURCE` + итоговая строка `<N> entries, <size>, trash: <path>, free: <bytes>` (D-19). Операция read-only.
- **FR-51:** `--list` помечает `missing` (запись без файла) и `orphan` (файл в корзине без записи в индексе).
- **FR-52:** `--restore` требует явного выбора: операнды-`id` (повторяемо или `--restore=<id>`), `--all`, `--path=<orig>`. Без выбора → `trash: --restore requires an id, --path or --all`, exit 1 (D-20).
- **FR-53:** `--restore`: при отсутствии родительского каталога или прав — ошибка по записи, остальные записи продолжают обрабатываться; занятая цель → `trash: cannot restore '<id>': destination exists (use -f)`; с `-f` → `<basename>.restored-<N>`; `--to=<dir>` — восстановление в указанный каталог.
- **FR-54:** Успешные `--restore`/`--purge` дописывают в индекс запись с новым `state` (`restored`/`purged`).
- **FR-55:** `--purge <id>...` / `--all` / `--older-than=<dur>` (`Nd`, `Nh`, `Nm`). Требуется подтверждение со списком количества и суммарного размера; без `-f` на не-TTY → отказ, exit 1, файлы целы (D-21).
- **FR-56:** `--fsck`: сверяет индекс и содержимое корзины (`missing`, `orphan`, `staged`, malformed lines); изменения — только с `--compact`.
- **FR-57:** `--init <path>...`: создаёт `.trash` (`1777 root:root`) в корнях разделов указанных путей; требует uid 0; идемпотентно; с `-v` печатает созданные пути; при существующей корректной корзине — exit 0 без изменений; при небезопасной (FR-26) — ошибка.
- **FR-58:** `---presume-input-tty` — служебная опция для тестов (зеркало `rm`): ведёт себя как «stdin — TTY». В `--help` и man-странице не документируется.

## 5. Нефункциональные требования

- **NFR-1 (атомарность):** одно верхнеуровневое перемещение = одна `renameat2`; состояний «нет ни там, ни там» не существует.
- **NFR-2 (производительность):** `trash -r <tree>` для дерева из 1 000 000 файлов выполняет O(1) системных вызовов поверх создания/проверки `.trash` и одной записи в индекс; обход дерева не выполняется; detection вложенных монтирований — из mountinfo. Время на 1 операнд < 20 мс на HDD.
- **NFR-3 (безопасность):** не требует root на пользовательских разделах; никогда не следует симлинкам внутри `.trash`; проверяет владельца/режим корзины; dirfd-операции (FR-27); индекс доступен только владельцу.
- **NFR-4 (сохранность данных):** не существует путь, при котором над исходным объектом вызывается `unlink`/`O_TRUNC`, кроме `--purge`/`--fsck --compact` (проверяется AC-24).
- **NFR-5 (переносимость):** Linux amd64/arm64; Go ≥ 1.24; `CGO_ENABLED=0`; только стандартная библиотека (`syscall`, `os`, `encoding/json`), без `golang.org/x/...`; статический бинарь.
- **NFR-6 (конкурентность):** корректная работа ≥ 2 параллельных процессов на одном разделе.
- **NFR-7 (изоляция):** записи только внутри `.trash`; нет сети, телеметрии, демонов, конфигов в `$HOME`.
- **NFR-8 (локаль/символы):** сообщения на английском; пути — произвольные байты (валидность UTF-8 не требуется); сортировка в `--list` byte-wise.
- **NFR-9 (читаемость кода):** один пакет `main` в `src/`, ≤ 500 строк на файл, глобальное состояние только в `main.go`; `gofmt -l src` пуст; `go vet ./src` без замечаний. rev.10 уточняет: «глобальное состояние» — это изменяемые данные нетестового кода; перечни и справочники внутри `_test.go`, которые служат входными данными проверок (списки паттернов, разрешённых номеров syscall, таблица позиций флагов), состоянием не считаются, но не должны меняться во время прогона — проверяется `-count=2`. Нетестовый код таких таблиц не содержит: FS-списки FR-22 выражены функциями со `switch`.

## 6. Ввод/вывод и данные

- **Вход:** argv (байтовые аргументы); stdin — только ответы на промпты; env: `TRASH_DIRNAME` (по умолчанию `.trash`), `TRASH_FORCE_UID` (для тестов, по умолчанию выключен), `TRASH_MOUNTINFO` (путь к mountinfo для тестов; по умолчанию `/proc/self/mountinfo`).
- **Выход:** stdout — `-v`, `--help`, `--version`, результаты `--list`/`--restore`/`--purge`/`--fsck`/`--init`; stderr — промпты и диагностика.
- **Пример записи индекса:**
  ```json
  {"v":1,"id":"251127094112-report.pdf","src":"/home/np/report.pdf","state":"trashed","utc":"2026-11-27T09:41:12Z","uid":1000,"gid":100,"mode":"0644","type":"file","size":12345,"dev":2051,"ino":987654,"nlink":1}
  ```
- **Жизненный цикл:** запись живёт в `index.jsonl` до `--restore`/`--purge`/`--fsck --compact`; автоматического истечения нет — только явный `--purge`.

## 7. Интерфейсы и интеграции

- `mountinfo(5)` — чтение; недоступен → fallback FR-20.
- `renameat2(2)` + `RENAME_NOREPLACE` (Linux ≥ 4.9) через `syscall`; `EOPNOTSUPP` → fallback FR-32.
- `statfs(2)` — магические номера ФС (FR-22); `flock(2)` — индекс; `openat`/`mkdirat`/`unlinkat` — работа с корзиной.
- Внешних демонов, сети и таймаутов нет.

## 8. Ошибки и краевые случаи

| Случай | Поведение | Вывод |
| --- | --- | --- |
| Нет такого файла | операнд пропущен | exit 1; с `-f` — exit 0, без сообщения |
| Каталог без `-r\|-d` | не перемещается | `cannot move 'd': Is a directory`, exit 1 |
| `.` / `..` (в т.ч. `dir/.`) | отклоняется | `refusing to remove '.' or '..' directory: skipping '<arg>'`, exit 1 |
| Операндов нет | ошибка | `missing operand` + try-help, exit 1; с `-f` — exit 0 |
| Неверная опция, файл `-foo` существует | ошибка | `Try 'trash ./-foo' to remove the file '-foo'.` |
| `.trash` отсутствует, корень раздела root-овый | файл на месте | `cannot create '/.trash': permission denied (create it as root: trash --init /)` |
| `.trash` принадлежит другому / битые права | файл на месте | `unsafe trash directory '/.trash': unexpected owner or mode` |
| Read-only FS (`/nix/store`) | файл на месте | `cannot move '<x>': read-only file system` |
| Псевдо-ФС (`/proc`, `/sys`, …) | отклоняется | `pseudo filesystem 'proc' is not supported` (rev.8: имя ФС берётся из mountinfo, как в FR-22; «procfs» в mountinfo не встречается) |
| `vfat` (`/boot`) | работает; sticky не поддерживается | однократное `trash: warning: '/boot/.trash': filesystem 'vfat' does not support the sticky bit` |
| `vfat` + симлинк/fifo | ошибка ОС | `cannot move 'link': invalid argument` |
| Одноимённые файлы в одну секунду | суффиксы `-1`, `-2` | `-v` показывает фактическое имя |
| Имя > 255 байт | усечение + 8 hex | `-v` показывает фактическое имя |
| Hard link `nlink>1` | перемещается | обычный вывод |
| Sticky-каталог (`/tmp`), чужой файл | ошибка ядра | `cannot move '/tmp/x': operation not permitted` |
| Запущенный бинарник | перемещается (отличие от `rm`/`ETXTBSY`) | обычный вывод; процесс работает на старом inode (A-5) |
| Точка монтирования внутри `-r`-дерева | отклоняется (FR-29) | `contains mounted directory '<sub>' (use --allow-mounted-subtrees)` |
| `--one-file-system` + чужая ФС в поддереве | отклоняется | `... (implied by --one-file-system)` |
| `-r /` | отклоняется | `it is dangerous to operate recursively on '/'` + `use --no-preserve-root to override this failsafe` |
| Операнд = корень раздела | отклоняется | `cannot move '/srv/np': filesystem root` |
| Операнд внутри `.trash` | отклоняется | `already in a trash directory` |
| `ENOSPC` при записи индекса | перемещение отменено или зафиксировано как `staged` | `cannot write trash index: no space left on device` |
| Параллельные вызовы | `flock`-сериализация | оба успешны, разные имена |
| Повреждённая строка индекса | пропуск | `index: skipping malformed line <N>` |
| Файл удалён из корзины вручную | `missing` | `--list` помечает; `--restore` даёт ошибку |
| `--restore` на существующий путь | пропуск записи | `cannot restore '<id>': destination exists (use -f)` |
| Недоступный каталог (`EACCES`) | сообщение с исходным, осмысленным errno | `cannot move '<x>': permission denied` |
| SIGINT/SIGTERM | остаток операндов не обрабатывается | exit 130 |
| Имя начинается с `-` | через `--` или `./-foo` | как `rm` |
| Две режимные опции | ошибка использования | `option --restore cannot be combined with --list` |

## 9. Ограничения

- **Технические:** Go stdlib без внешних зависимостей; Linux-only (`renameat2`, `statfs`, `mountinfo`); статический бинарь, `CGO_ENABLED=0`; полная поддержка `ext4/xfs/btrfs/zfs/tmpfs`, ограниченная — `vfat/exfat`.
- **Проектные:** имя бинаря `trash`; репозиторий `/home/np/projects/personal/linux-trash`; сборка `go build -o trash ./src`, тесты `go test ./src/`; `make` в системе отсутствует — обвязка на shell/go.
- **Внешние:** ядро Linux ≥ 4.9 (`RENAME_NOREPLACE`); читаемый `/proc/self/mountinfo`; референс `work/coreutils` (gitignored, commit зафиксирован в README).

## 10. Решения, альтернативы, риски

- **D-1:** Go, бинарь `trash`.
- **D-2:** fallback-корзин и `copy` при `EXDEV` нет. *Rejected:* XDG `~/.local/share/Trash` (неатомарно, два экземпляра данных).
- **D-3:** корень раздела — по `/proc/self/mountinfo` (корректно для вложенных ZFS-датасетов и bind-монтирований), fallback — `st_dev` walk-up. *Rejected:* только `st_dev` walk-up (для bind-монтирований даёт неверный корень).
- **D-4:** `<root>/.trash/<uid>/`, режимы `1777`/`0700`/`0600`. *Rejected:* имена вместо uid (ломается без passwd-записи, при idmap, при переименовании).
- **D-5:** суффиксы `-N` при коллизии, UTC, плоская структура внутри корзины пользователя.
- **D-6:** *ОТМЕНЕНО* (замечание пользователя) — вместо позиционных подкоманд только режимные опции.
- **D-7:** полный набор флагов GNU, реализуется поэтапно.
- **D-10:** двухфазный журнал `staged → trashed`; цена — `fsync` на операнд.
- **D-12:** XDG `.trashinfo` не поддерживается.
- **D-13:** `--no-preserve-root` — no-op с сохранением проверки на сокращение.
- **D-14:** `-v` — одна строка на операнд. *Rejected:* построчный вывод дерева (противоречит NFR-2).
- **D-15:** `--one-file-system` — совместимый псевдоним политики FR-29; частичный skip, недостижимый при whole-tree `rename`, не реализуется.
- **D-16:** `--init` — **подтверждено**.
- **D-17:** hard links перемещаются молча — **подтверждено**.
- **D-18:** компакция индекса только в `--fsck --compact`.
- **D-19:** итоговая строка в `--list` — **подтверждено**.
- **D-20:** `--restore` без выбора — ошибка — **подтверждено**.
- **D-21:** `--purge` без `-f` на не-TTY — отказ — **подтверждено**.
- **D-22 (новая):** режимные операции только как опции, чтобы не менять контракт `rm` — **решение пользователя**.
- **D-23 (Q-1):** поддерево с точками монтирования — **отклонять по умолчанию**, обход через `--allow-mounted-subtrees`. *Rejected:* переносить молча (уносит ZFS-датасеты).
- **D-24 (новая, замечание пользователя):** плоская структура исходников в `src/`, один пакет `main`.
- **D-25 (новая):** `--dry-run` — расширение (этап 2) — **подтверждено**.
- **Risk: whole-tree `rename` утаскивает вложенные монтирования** → mitigation: FR-29 (отклонение) + предупреждение при явном согласии.
- **Risk: корзина на `tmpfs` (`/tmp`, `/dev/shm`) живёт в RAM** → mitigation: предупреждение в README и в выводе.
- **Risk: неограниченный рост `.trash`** → mitigation: `--purge --older-than`, пример systemd timer в README (реализация — вне области).
- **Risk: sticky `.trash` и локальный атакующий** → mitigation: FR-26/FR-27 + root-only тесты.
- **Risk: `vfat`/`exfat` не поддерживают симлинки, sticky, часть имён** → mitigation: честная передача ошибки ОС, предупреждение sticky, документирование.

## 11. Отличия от `rm` (обязательный раздел README и man-страницы)

| # | Отличие | Причина |
| --- | --- | --- |
| X-1 | Операция — `rename` в корзину, а не `unlink`; сообщения `cannot move` вместо `cannot remove` | назначение инструмента |
| X-2 | `-v`: `trashed '<arg>' -> '<path>'`, одна строка на операнд | whole-tree `rename`, NFR-2 |
| X-3 | `--one-file-system` отклоняет операнд целиком (GNU: warning + частичный skip, exit 0) | whole-tree `rename` нельзя выполнить частично |
| X-4 | Поддерево с точками монтирования отклоняется (GNU удаляет поэлементно) | D-23 |
| X-5 | `--no-preserve-root` принимается без эффекта | `/` нельзя переместить |
| X-6 | Перемещение занятого исполняемого файла разрешено (`rm` даёт `ETXTBSY`) | `rename` этого не требует |
| X-7 | Расширения `--list\|--restore\|--purge\|--fsck\|--init\|--dry-run\|--allow-mounted-subtrees\|--fail-fast` | функции корзины |
| X-8 | Отдельный индекс `.trash/<uid>/index.jsonl` | требование пользователя |
| X-9 | Котирование имён всегда в C-locale семантике: байты ≥ 0x80 выводятся как \NNN; rm в UTF-8 locale печатает их буквально | стабильный вывод у скриптов (NFR-8); проверено корпусом `q-utf8-accent`, `q-nonutf8` |
| X-10 | Операнд с последним компонентом `.` или `..` отвергается **до** обращения к ядру: `refusing to remove '.' or '..' directory: skipping '<arg>'` (FR-5). `rm` без `-r` успевает получить `EISDIR` и печатает `cannot remove 'dir/.': Is a directory`; с `-f` и отсутствующим родителем (`rm -f missing/.`) `rm` молча выходит с 0, `trash` отказывает и даёт exit 1 | `rename` в корзину внутри перемещаемого дерева — это `EINVAL`/`ELOOP`, а не «файл не удалён»; отказ по написанию дёшев и предсказуем. Код возврата без `-f` совпадает с `rm` (1). Корпус: `dot-plain`, `dot-component`, `dotdot-component` |
| X-11 | Отклоняется любой операнд, у которого в разрешённом пути есть компонент `.trash` (или имя корзины из `TRASH_DIRNAME`), даже если корзиной он не является: `~/.cache/.trash/notes` `rm` переместил бы, `trash` отвечает `already in a trash directory` | FR-24 требует отказывать всегда; проверить «это действительно корзина этого раздела» нельзя без записи в неё, а ложный отказ здесь — одна лишняя строка в сообщении, ложное разрешение — корзина внутри корзины. Флага обхода нет: если такой путь окажется нужен, пересматривать надо FR-24 |

## 12. Acceptance criteria

- **AC-1 (FR-1, FR-11):** Given файл `f` в `/tmp/x`, when `trash -v f`, then exit 0; `f` отсутствует; `/tmp/.trash/<uid>/YYMMDDHHMMSS-f` существует; stdout = `trashed 'f' -> '/tmp/.trash/.../...-f'`; в `index.jsonl` запись `state:"trashed"` с `src:"/tmp/x/f"`.
- **AC-2 (FR-1, FR-2):** Given файл с именем `list` в cwd: `trash list` перемещает его в корзину (exit 0) — контракт `rm` сохранён, позиционные подкоманды не распознаются; `trash --list list` запускает режим списка с фильтром `list`.
- **AC-3 (FR-3, FR-6, FR-7):** Табличный паритет-тест по golden-набору `testdata/rm-baseline` (опции × операнды: stdout/stderr/exit) против реального `rm`; различия — только перечисленные в §11.
- **AC-4 (FR-5):** `trash .`, `trash ..`, `trash dir/.` → exit 1, `refusing to remove '.' or '..' directory: skipping '<arg>'`, содержимое дерева не изменилось.
- **AC-5 (FR-8, FR-9):** Матрица {`-f`, `-r`, `-d`} × {несуществующий, файл, пустой каталог, непустой каталог, симлинк, висячий симлинк, fifo} с фиксированными exit/сообщениями; `trash -f` без операндов → exit 0; `trash` без операндов → `missing operand`, exit 1.
- **AC-6 (FR-12, FR-13, FR-14):** `---presume-input-tty` + write-protected файл → промпт `remove write-protected regular file 'x'? `; `y` → перемещено, `n`/EOF → нет, exit 0; root без `-i` → промптов нет; симлинк без `-i` → промптов нет; `-I` на 4 операндах → ровно 1 промпт, отказ → exit 0 и ни один файл не тронут; `-I -r` → 1 промпт; `--interactive=never` → 0 промптов; `--interactive=yes` ≡ `-i`.
- **AC-7 (FR-4):** `trash -r /` → `it is dangerous to operate recursively on '/'` + `use --no-preserve-root to override this failsafe`, exit 1; `trash --no-pre /` → `you may not abbreviate the --no-preserve-root option`, exit 1; `--preserve-root=all <arg-on-own-device>` → `skipping ...` + `and --preserve-root=all is in effect`, exit 1; `--preserve-root=nope` → `unrecognized --preserve-root argument`, exit 1.
- **AC-8 (FR-20, FR-21):** Для `/srv/np/x` (ZFS `hirel/np`) → `/srv/np/.trash`; для `/srv/np/projects/work/satcom/bkzs-fpga/x` → `<mountpoint>/.trash`; для `/tmp/x` → `/tmp/.trash`. Ожидаемый корень сверяется с `df --output=target` для того же пути.
- **AC-9 (FR-22):** `trash /proc/self/...`, `trash /sys/...` → `pseudo filesystem ... is not supported`, exit 1, объект цел.
- **AC-10 (FR-23, FR-24):** `trash /srv/np` → `filesystem root`; `trash /.trash/anything` → `already in a trash directory`; оба exit 1.
- **AC-11 (FR-15, FR-29, D-23):** Given каталог `t` с вложенным монтированием `t/m`: `trash -r t` → exit 1, `contains mounted directory 't/m' (use --allow-mounted-subtrees)`, `t` цел; `trash --one-file-system -r t` → то же + `(implied by --one-file-system)`; `trash --allow-mounted-subtrees -v -r t` → перемещено + предупреждение `will travel with`.
- **AC-12 (FR-25, FR-26, FR-28, FR-57):** `trash --init <tmpfs>` от root → `<mnt>/.trash` `1777 root:root`; от пользователя на root-овом разделе → сообщение FR-28, exit 1; `chmod 0777` без sticky или `chown` на другого → `unsafe trash directory ...`; замена `<uid>`-каталога симлинком → отказ, объект не перемещён; повторный `--init` → exit 0 без изменений.
- **AC-13 (FR-31, FR-32):** Перенос второго одноимённого файла в ту же секунду (фиксированные часы) → суффикс `-1`, третьего → `-2` (перебор `-1`, `-2`, … по FR-32; первый файл получает имя без счётчика); имя из 300 байт → длина ≤ 245 после усечения и ≤ 255 с учётом счётчика, содержит `-<8 hex>`, `src` в индексе полный, `--restore` возвращает исходное имя.
- **AC-14 (FR-42, NFR-1):** Crash-тест (SIGKILL между `staged` и `trashed`): объект либо на месте, либо в корзине с полной записью; ни одного объекта, отсутствующего везде; `--fsck` классифицирует как `staged`; `--restore <id>` возвращает файл.
- **AC-15 (NFR-2, FR-35):** `trash -r` дерева из 1 000 000 файлов: < 2 с; ровно один `renameat2` на операнд; `strace -c` не содержит `getdents` для дерева.
- **AC-16 (FR-33, FR-34):** симлинк перемещён как симлинк (`readlink` сохранён); hard link (`nlink=2`): объект в корзине, второй путь на месте, exit 0, предупреждений нет.
- **AC-17 (FR-36, FR-37):** `trash ok1 missing ok2` → `ok1` и `ok2` в корзине, ошибка по `missing`, exit 1; `--fail-fast` → `ok2` не тронут; SIGINT → exit 130, уже перемещённые не откатаны.
- **AC-18 (FR-40..FR-43, NFR-6):** 10 параллельных `trash` на 10 файлов → 10 валидных строк, ни одна не испорчена, `id` уникальны; битый байт в строке 1 → остальные читаются, `index: skipping malformed line 1`.
- **AC-19 (FR-50, FR-51):** `--list` из `/tmp/x` показывает записи с `src` в `/tmp/x` и не показывает записи `/tmp/y`; `--all` показывает обе; `--json` — валидный JSONL без человек-текста; файл, удалённый из корзины вручную, помечен `missing`; файл без записи — `orphan`.
- **AC-20 (FR-52, FR-53, FR-54):** `--restore <id>` возвращает объект точно в `src` с исходными `mode`/mtime и дописывает `restored`; при занятой цели → exit 1, объект в корзине; `-f` → `<name>.restored-1`; `--restore` без выбора → ошибка FR-52; `--to=/tmp/z` кладёт в `/tmp/z`.
- **AC-21 (FR-55):** `--purge --older-than=1d` на записи возрастом 2 дня (подменный `utc`) удаляет файл и дописывает `purged`; `--purge --all` на не-TTY без `-f` → exit 1, файлы целы; с `-f` → удалены.
- **AC-22 (FR-45, FR-56):** `--fsck` на повреждённой корзине сообщает `missing`, `orphan`, `staged`, `malformed`; `--fsck --compact` сохраняет все `trashed`-записи, убирает `restored`/`purged`, размер индекса не больше исходного.
- **AC-23 (FR-2a, FR-2b, FR-2c, FR-58):** `--list --restore x` → ошибка FR-2a; `--restore x -r` → ошибка FR-2b; `--all` без режимной опции → ошибка; `---presume-input-tty` отсутствует в `--help`.
- **AC-24 (NFR-4, FR-30):** Статический контроль (половина `unlinkguard_test.go` проверена на этапе 0, усиление rename-частью — на этапе 1): вызовы `unlink`/`Remove` допустимы только в путях `--purge`/`--fsck --compact`; разрушающий вызов нельзя спрятать за значением (алиас, поле, замыкание) — именоваться должен сам вызов; номер syscall из разрешённого списка обязан иметь задокументированную раскладку аргументов, иначе его флаги не читает ни одно правило; номер опознаётся по объекту из `info.Uses` (пакетная константа), а не по написанию, и словарь флагов (open vs rename) фиксируется в раскладке (rev.11). Перечень разрешённых мест — `docs/allowlist.md` (там же формат ключей и правила обслуживания); unit-тест с таблицей — `TestDeletionAllowListIsExact`; интеграционный тест подтверждает, что ни одна ошибка (EROFS/EACCES/EINVAL/ENOSPC/symlink-атака) не приводит к исчезновению объекта.
- **AC-25 (FR-38):** `--dry-run -r dir` → ничего не изменено (`find -newer` пуст), в stderr `(dry-run)`-строки; `--dry-run missing` → exit 1.
- **AC-26 (FR-1, FR-7, NFR-5):** `trash --bogus` → exit 1 + try-help + `Try 'trash ./-foo' ...` при наличии файла `-foo`; `--help`/`--version` → exit 0; `go build` с `CGO_ENABLED=0` даёт статический ELF (`file`: `statically linked`).

## 13. Проверка и доказательства

- **Unit:** разбор argv (включая `--interactive=yes`, `--no-preserve-root`, режимные опции и FR-2a..2c), quoting, генерация имён/коллизий/усечение, парсинг mountinfo и выбор корня, классификация `statfs`, JSONL-читатель с повреждёнными строками и правило «последняя запись выигрывает», проверки FR-20..FR-29, парсер `--older-than`.
- **Паритет с `rm`:** golden-набор `testdata/rm-baseline`, генерируемый `scripts/baseline.sh` из системного `rm` (9.11) и воспроизводимый из `work/coreutils`; отличия §11 — в явном allow-list.
- **Интеграционные (без root, tmpfs + рабочий раздел):** AC-1..AC-11, AC-13, AC-16..AC-23, AC-25.
- **Root-only (skip без root):** AC-12 (`--init`, sticky, hostile `.trash`), AC-6 под root.
- **Crash/stress:** AC-14, AC-15, AC-18.
- **Доказательства:** вывод `go test ./src/`, golden-файлы, вывод `strace -c` для AC-15, README с §11 и политикой очистки, `doc/trash.1`, чек-лист AC (обновляется по мере закрытия).

## 14. Структура исходников

```
go.mod                    # module, go 1.26, без внешних зависимостей
src/                      # package main, без подпапок
  main.go                 # точка входа, диспетчер режимов
  cli.go                  # GNU-совместимый разбор argv
  quoting.go              # shell-escape котирование имён
  prompt.go               # yesno, промпты (stderr), write-protected-проверка
  messages.go             # тексты, errno -> диагностика, exit-коды
  fsroot.go               # mountinfo, statfs, выбор корня раздела
  trashdir.go             # корзина: discovery/создание/проверки, dirfd/renameat2 helpers
  checks.go               # FR-5, FR-21..FR-24, FR-29
  naming.go               # UTC-префикс, усечение, счётчик коллизий
  index.go                # JSONL, flock, чтение, компакция
  move.go                 # moveOne, moveTree, классификация lstat
  list.go  restore.go  purge.go  fsck.go  init.go  version.go
  *_test.go
scripts/baseline.sh       # генерация testdata/rm-baseline
testdata/rm-baseline/     # golden stdout/stderr/exit реального rm
docs/requirements.md      # этот документ
doc/trash.1               README.md
work/                     # coreutils как референс (gitignored)
```
Сборка: `go build -o trash ./src`. Тесты: `go test ./src/`. Стиль: `gofmt -l src` пуст, `go vet ./src` чист, ≤ 500 строк на файл (NFR-9).

## 15. План реализации

- **Этап 0 — каркас (0.5 дня):** `go.mod`, `src/` с заготовками, `go build -o trash ./src`, `go test ./src/`, `gofmt`/`go vet`; `scripts/baseline.sh` + первые golden-кейсы (`-f` без операндов, `--no-preserve-root`, `--interactive=yes`, leading-hyphen, `dir/.`); в README — ссылка на `work/coreutils@f73b4c9` как референс. *Gate:* сборка и тесты зелёные.
- **Этап 1 — ядро (2–3 дня):** разбор argv (FR-1..FR-10, FR-13 без `-I`), классификация `lstat`, `.`/`..`, корень раздела и проверки (FR-20..FR-24, FR-29), корзина + security (FR-25..FR-28), имена (FR-31/32), `renameat2(RENAME_NOREPLACE)` (FR-30), индекс с `flock` и двухфазным журналом (FR-40..FR-44), `-f -i -r -d -v --`, `--fail-fast`. *Gate:* AC-1, AC-2, AC-4, AC-5, AC-8, AC-9, AC-10, AC-11, AC-13, AC-16, AC-17, AC-18, AC-26.
- **Этап 2 — остаток флагов (1 день):** `-I`, `--interactive`, `--one-file-system`, `--preserve-root[=all]`, `--no-preserve-root`, `--help`, `--version`, `--dry-run`, `---presume-input-tty`; паритет по golden-набору; README §11. *Gate:* AC-3, AC-6, AC-7, AC-15, AC-25.
- **Этап 3 — журнал и возврат (1–2 дня):** `--list` (+`--json`, `--all`, `--fs`, `--state`, summary), `--restore` (`-f`, `--path`, `--to`, `--all`), `--purge` (`--older-than`, `--all`, подтверждения), `--fsck` (`--compact`), `--init`. *Gate:* AC-12, AC-19..AC-22, AC-23.
- **Этап 4 — hardening и доставка (1–2 дня):** crash-тест AC-14, стресс AC-15, root-only тесты, аудит AC-24, man-страница, README (быстрый старт, alias-миграция, политика очистки, предупреждения про tmpfs/vfat), сборка статического бинаря, финальный прогон AC. *Gate:* AC-14, AC-15, AC-24 и закрытие всего чек-листа AC.

## 16. Предположения и открытые вопросы

### Принятые предположения
- **A-1:** «при любой ошибке — без удаления» = никогда не выполнять `unlink`/copy-fallback; при невозможности `rename` данные остаются нетронутыми.
- **A-2:** тексты сообщений — GNU-формулировки с префиксом `trash:`; там, где операция — перемещение, допустимо `cannot move` вместо `cannot remove`. Парсинг сообщений скриптами требованием не считается.
- **A-3:** на промпте первый символ `y`/`Y` = согласие, иначе (включая EOF) — отказ; локализация не требуется.
- **A-4:** `tmpfs` — обычная ФС: корзина в `/tmp`, `/dev/shm` допустима с предупреждением.
- **A-5:** перемещение занятого исполняемого файла разрешено; процесс продолжает работать на старом inode.
- **A-6:** `-v` для `-r`-дерева — одна строка (D-14).
- **A-7:** `--list` без операндов = записи из cwd; `--restore` без выбора = ошибка (D-20).
- **A-8:** detection вложенных монтирований выполняется по `/proc/self/mountinfo` текущего mount namespace; нестандартные namespaces — вне области.

### Неблокирующие открытые вопросы
- **Q-4:** нужен ли экспорт/импорт XDG `.trashinfo` для GUI-корзин — сейчас вне области; владелец: пользователь.
- **Q-5:** глубина поддержки `vfat`/`exfat` — сейчас «честная ошибка ОС + предупреждение sticky»; уточнить после этапа 1.
- **Q-6:** политика автоматической очистки (systemd timer) — пример в README, реализация вне области.

### Блокирующие вопросы
- Нет. Q-1 закрыт решением «отклонять» (D-23).

## 17. Протокол решений пользователя

| Раунд | Замечания/решения |
| --- | --- |
| 1 | Go; бинарь `trash`; без fallback-корзин; `index.jsonl`; плоская структура, `-N` при коллизии, UTC; подпапки по пользователям; hard links молча; pseudo-ФС — отказ; `list`/`restore`/`purge` не должны ломать контракт `rm`; полные флаги, но поэтапно |
| 2 | продолжать с остальными операндами (exit 1 в конце) + `--fail-fast`; `.trash` `1777` + `<uid>/0700` + проверки безопасности; `--list` по умолчанию = из cwd; `/` — отказ безусловно, `--no-preserve-root` no-op |
| 3 | **отменить позиционные подкоманды** → только `--list`, `--restore`, `--purge`, `--fsck`, `--init`; склонировать `coreutils` в `work/` (gitignore) и использовать исходники `rm` как референс; **упростить структуру: всё в `src/` без подпапок** |
| 4 | Q-1: поддерево с монтированиями **отклонять**; подтвердить `--init`, summary в `--list`, строгость `--purge`, `--restore` без выбора = ошибка, `--dry-run`; **ТЗ одобрен** |
| rev.4 | Ревью этапа 0 (FAIL, major): FR-2b переписан закрытым списком (реализация была шире формулировки); добавлен X-9 (котирование в C-locale); корпус quoting расширен до 60 имён, включая brute-force набор из `a`, `'`, `"`, backslash и `\001` |
| rev.5 | Подэтап 1a: FR-22 переформулирован — признак псевдо-ФС берётся из имени ФС в mountinfo, `f_type` остаётся fallback (замер `statfs` на всех разделах машины разработки: `devtmpfs` даёт `TMPFS_MAGIC`, отличие от `tmpfs` по `f_type` невозможно; заодно уточнены реальные значения `configfs`/`bpf`); в §6 добавлен `TRASH_MOUNTINFO`; в AC-24 явно разделены статическая (этап 0/1) и интеграционная (этап 4) половины |
| rev.6 | Ревью подэтапа 1a: AC-13 противоречил FR-32 (суффикс `-2` вместо `-1` для второго файла) — AC исправлен; FR-22 дополнен явным описанием ограничений fallback-режима (devtmpfs разрешён без mountinfo; devpts/hugetlbfs/nsfs/fuse/overlay вне закрытого списка) и требованием фиксировать источник магических номеров; добавлено требование каноничности пути перед выбором корня (FR-20) |
| rev.7 | Ревью подэтапа 1a (round 2, major FR-31): формулировка «если длина > 255» была невыполнимой вместе с резервом — имя 250 байт не усекалось бы, но с `-9999` не проходило бы по `namei`. Порог усечения зафиксирован как `L − 2R`; добавлено, что имя не начинается с `-` и что `""`, `.`, `..`, имя с `/` — ошибка программиста, а не пользователя |
| rev.8 | Ревью подэтапа 1a (round 3, minor FR-22): §8 обещал сообщение `pseudo filesystem 'procfs'`, тогда как FR-22 подставляет имя ФС из mountinfo, где это `proc`; расхождение устранено в пользу FR-22 |
| rev.9 | Ревью подэтапа 1a (round 5, R5-6): в FR-31 назван алгоритм дайджеста — первые 4 байта SHA-256. Формулировка «детерминированный дайджест» появилась как упрощение, а реализация какое-то время использовала FNV-1a; правка убирает расхождение, требование к длине (8 hex) не менялось |
| rev.10 | Ревью подэтапа 1a (round 5/6, R7-6): NFR-9 запрещает глобальное состояние вне `main.go`, но не говорит, что делать со справочными таблицами в тестах — из-за чего на один и тот же критерий получился двойной стандарт (`archSupportsSyscalls` ради этого сделали константой, а карты паттернов остались). Нетестовые таблицы убраны вовсе, для тестовых введено определение выше |
| rev.11 | Ревью подэтапа 1a (round 8, R8-2): AC-24 дополнен требованием к аргументам сырых вызовов — номер syscall из разрешённого списка обязан иметь задокументированную раскладку (где слово флагов, почему его нет). Закрытость списка номеров сама по себе не мешала `SYS_OPEN`/`SYS_CREAT` пройти контроль: R5-1 лечил один номер, механизм остался. Перечень — в `docs/allowlist.md` |
| rev.12 | Ревью подэтапа 1c1 (major MINOR-3, note 3): в §11 внесены X-10 и X-11 — отличия, которые реализация FR-5 и FR-24 даёт уже сейчас, а AC-3 на этапе 2 сверяет с корпусом `rm` и не прощает незадокументированного расхождения. Требования FR-5 и FR-24 не менялись: формулировки были верными, отсутствовала обязательная запись об отличии от `rm` |
