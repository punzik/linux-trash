# Docker-гейт: герметичная среда прогонов

Все сборки, тесты, корпус, матрица мутантов и прогоны собранного бинаря идут в контейнере,
а не на файловой системе хоста. Единственный хостовый путь внутри — этот репозиторий,
смонтированный read-only. Причина: агент однажды выполнил `rm --no-preserve-root` против
машины разработки и стёр домашний каталог; песочница из scratch защищает только до тех
пор, пока команда из неё не вышла.

## 1. Артефакты

| Файл | Что это |
| --- | --- |
| `scripts/gate.sh` | единая точка входа; на хосте диспетчеризует, внутри контейнера исполняет шаг |
| `scripts/Dockerfile` | образ гейта: Go, clang, python3, git, strace, util-linux; пользователь `gate` (uid 1000), `TMPDIR=/scratch` |
| `scripts/baseline.sh` | запись поведения `rm` в `testdata/rm-baseline` |
| `scripts/mutants.py` | матрица мутантов; работает на копии дерева |
| `scripts/docrefs.py` | проверка, что документы не цитируют несуществующее |
| `work/` | gitignored: клон coreutils, логи прогонов, временные артефакты |

Образ собирается `scripts/gate.sh build` (внутри — `docker build -f scripts/Dockerfile`);
`docker build .` в корне намеренно падает: этот образ — тестовая среда, а не способ
собрать программу. Программа собирается `go build -o trash ./src`.

## 2. Устройство

- **Только репозиторий read-only в `/src`.** Путь выводится из расположения `gate.sh` и
  проверяется до `docker run`: копия скрипта вне checkout'а останавливается, иначе `..`
  превратился бы в `/` и гейт смонтировал бы корень хоста. Аргумента, добавляющего
  mount, нет.
- **Копия дерева в `/work/trash`.** Read-only mount не даёт собрать бинарь, переписать
  golden или мутировать `src/`; копия даёт, а хостовое дерево остаётся недоступным.
- **`--tmpfs /tmp`.** `/tmp` в контейнере — своя tmpfs, как на машине разработки.
- **`/scratch` — volume и `TMPDIR`.** Несколько тестов кладут корзину в корень ФС
  операнда; в overlay этим корнем был бы `/`, и тест просил бы запись в `/`. Volume —
  обычная ФС на диске, а не tmpfs, что нужно корпусу (FR-22).
- **`/srv/data` — volume на диске.** Корень для тестов AC-8/10/14/18; тесты получают его
  через `TRASH_TEST_DISK_ROOT=/srv/data`, который выставляет гейт. Окно AC-18 — это
  `fsync` журнала: на диске миллисекунды, на tmpfs микросекунды.
- **Scratch и data — volume'ы одного прогона** с id в имени (`trashgate-scratch-<id>`,
  `trashgate-data-<id>`); trap удаляет их на EXIT/INT/TERM. Общий остаётся только
  `trashgate-gocache` — content-addressed кеш сборки, он не влияет на результат.
- **Имена volume'ов проверяются.** Переменные `TRASH_GATE_*_VOLUME` принимают имя
  volume'а, а не путь: `-v /home/user:/srv/data` docker понял бы как bind, а uid 1000
  внутри — тот же uid пользователя. `check_volume_name` падает на путь, монтирование —
  `--mount type=volume`.
- **`--security-opt seccomp=unconfined`.** Дефолтный профиль отвечает `EPERM` на
  `unshare(2)`, без него mount-тесты AC-11 скипаются. Capability не добавляются;
  `--privileged` нет — он открывает устройства хоста.
- **Шаг зелёный только если зелёны все проверки внутри.** `_check` собирает статусы;
  `gofmt -l` с нулём и списком файлов, `vet`, сборка и тесты — каждая проверка отдельно.
- **Hygiene в том же контейнере, в конце каждого шага.** Проверяются `/scratch`, `/`,
  `/tmp`, `/dev/shm`, `/srv/data`, `/var/tmp`, `/work` на `trash-ac*`, `.trash` и
  `gate-fsync-probe`; stderr `find`/`ls` не глушится — не смогла посмотреть, значит красная.
- **Лог — копия из docker, а не поток терминала.** После шага `docker logs` сохраняется в
  `work/gate-<шаг>-<id>.log`; короткий лог (не дошёл до последней строки) делает шаг
  красным. `--rm` поэтому не используется: он унёс бы лог вместе с контейнером.
- **Reaper.** Следующий прогон подбирает контейнеры и volume'ы убитых прогонов по метке
  `run id` и owner'у; чужие объекты не трогаются.

## 3. Команды

```sh
scripts/gate.sh build              # пересобрать образ
scripts/gate.sh gate               # весь гейт, один итог
scripts/gate.sh suite              # gofmt, vet, build, go test -count=1
scripts/gate.sh test2              # -count=2 и -shuffle=on
scripts/gate.sh race               # CC=clang go test -race
scripts/gate.sh corpus             # AC-3, корпус rm
scripts/gate.sh retry              # AC-18, окно коллизии
scripts/gate.sh crash              # AC-14; SKIP красный
scripts/gate.sh baseline           # перезапись в /scratch/golden, golden не трогает
scripts/gate.sh portbuild          # статический ELF на трёх архитектурах
scripts/gate.sh docrefs            # ссылки в документах
scripts/gate.sh dupecomments       # скопированный абзац комментария
scripts/gate.sh nfr9               # ≤ 500 строк на файл
scripts/gate.sh hygiene            # проверка общих корней
scripts/gate.sh mutants [--affected=<range>]
scripts/gate.sh ac15               # миллион файлов
scripts/gate.sh disk [PATH]        # fsync и NFR-2; по умолчанию /srv/data
scripts/gate.sh shell              # интерактивный shell в копии дерева
scripts/gate.sh run CMD            # произвольная команда в копии дерева
```

Неинтерактивный прогон оставляет лог в `work/gate-<имя>-<id>.log`. Числа из контейнера —
контейнерные; тайминги хоста и контейнера не сравнивать.

## 4. Чего здесь принципиально нет

- Хостовых путей, кроме репозитория; `$HOME`, `/` и точки монтирования хоста не
  монтируются никогда.
- `--privileged`, loop-устройств, сети хоста: `/dev/loop*` не имеют namespace'ов и
  остаются в ядре хоста, поэтому loop не используется.
- Root-набора: `docker run --user 0` — этап 5, только под контролем пользователя.
- Проверки NFR-2 «красным»: порог сформулирован для HDD, гейт меряет свой том; шаг
  печатает число и вердикт, но не краснеет.
- Живого vfat/exfat: в образе таких ФС нет; поведение закреплено текстом и тестом sticky.
