# Ключи s3proxy

Нужны два ключа — оба только для подписи артефактов:

| Ключ | Что подписывает | Куда |
|---|---|---|
| GPG `slink` | `Release`, `Release.gpg`, `InRelease` (apt) | `REPO_GPG_KEY` (base64) |
| RSA `slink-apk.rsa` | `.apk` и `APKINDEX` (apk) | `APK_SIGN_KEY` (base64) |

SSH-ключ не нужен: публикация идёт через S3 + `repo-pub`.

## Генерация

```bash
cd release/keys
./generate.sh
```

Скрипт идемпотентен: существующие ключи не трогает. Пересоздать с нуля —
`./generate.sh --force` (необратимо: клиенты с прежними ключами перестанут
принимать репозиторий).

Флаги:

- `--out DIR` — куда положить приватные файлы (по умолчанию `release/keys/`);
- `--force` — удалить и сгенерировать заново.

## Что появится

```
release/keys/            (в .gitignore, кроме README и generate.sh)
  gpg/                   GNUPGHOME с ключом slink
  slink.asc           приватный GPG-ключ (armored, для бэкапа)
  slink.gpg           публичный GPG-ключ (binary)
  slink.asc.pub       публичный GPG-ключ (armored)
  slink-apk.rsa            приватный RSA-ключ apk
  slink-apk.rsa.pub        публичный RSA-ключ
  secrets.env            base64-значения для Gitea Secrets (0600)
```

Публичные ключи дополнительно копируются в `release/apt/` и `release/apk/`;
при публикации джобы экспортируют их в S3, так что коммитить их не обязательно.

## Секреты Gitea

Репозиторий `slink/s3proxy` → Settings → Actions → Secrets:

| Секрет | Значение |
|---|---|
| `REPO_GPG_KEY` | base64 содержимого `slink.asc` |
| `APK_SIGN_KEY` | base64 содержимого `slink-apk.rsa` |

Взять из `secrets.env` или скопировать прямо из приватных файлов:

```bash
./to-gitea.sh --gpg    # REPO_GPG_KEY из slink.asc
./to-gitea.sh --apk    # APK_SIGN_KEY из slink-apk.rsa
./to-gitea.sh --both   # по очереди, с паузой между ними
```

Скрипт кодирует base64 без переносов и кладёт в буфер обмена
(`pbcopy`, `wl-copy`, `xclip`, `xsel`). Значение не печатается в терминал.
Для вывода в файл — `./to-gitea.sh --gpg --print > /tmp/repo_gpg.b64`.

## Важно

- `release/keys/` не коммитится (кроме README, `generate.sh` и `to-gitea.sh`).
- GPG-ключ создаётся без пароля: это sign-only ключ для метаданных apt, не для
  переписки. Пароль в CI всё равно некому вводить.
- Без приватных ключей нельзя выпустить новый релиз; без резервной копии
  потеря ключа означает смену ключей у всех клиентов.
- Проверить, что ключ читается: `gpg --list-secret-keys` (с
  `GNUPGHOME=release/keys/gpg`) и `openssl rsa -in slink-apk.rsa -check`.
