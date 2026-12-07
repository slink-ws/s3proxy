#!/usr/bin/env python3
# release/ci/jq_compat.py — минимальная замена jq для s3.sh на macOS.
# s3.sh использует фиксированный набор фильтров; здесь реализованы только они.
# На Linux jq есть и сюда не попадаем. Неизвестный фильтр — громкая ошибка.
#
# Поддержано: -n -c -r -s -R --arg --argjson; фильтры:
#   {a:$x,...} / {keys:.}, ., .files|length, .files[N].f,
#   to_entries[] | "header = ...", select(.key==$k) | .url,
#   .copied // "dry", .objects // "dry", .conflicts[]?, .objects[]?.key,
#   .deleted // 0, .versions // 0, .skipped // 0, -s .
import json
import re
import sys


def fail(msg):
    sys.stderr.write("jq_compat: %s\n" % msg)
    sys.exit(5)


def parse_args(argv):
    flags = set()
    named = {}
    filt = None
    i = 0
    while i < len(argv):
        a = argv[i]
        if a in ("--arg", "--argjson"):
            if i + 2 >= len(argv):
                fail("%s без значения" % a)
            key = argv[i + 1]
            val = argv[i + 2]
            named[key] = json.loads(val) if a == "--argjson" else val
            i += 3
            continue
        if a.startswith("--"):
            if a == "--null-input":
                flags.add("n")
            elif a == "--compact-output":
                flags.add("c")
            elif a == "--raw-output":
                flags.add("r")
            elif a == "--slurp":
                flags.add("s")
            elif a == "--raw-input":
                flags.add("R")
            else:
                fail("неизвестный ключ %s" % a)
            i += 1
            continue
        if a.startswith("-") and len(a) > 1:
            for ch in a[1:]:
                if ch not in "ncsrR":
                    fail("неизвестный ключ -%s" % ch)
                flags.add(ch)
            i += 1
            continue
        if filt is not None:
            fail("лишний аргумент %s" % a)
        filt = a
        i += 1
    if filt is None:
        fail("нет фильтра")
    return flags, named, filt


def read_values(raw, slurp):
    text = sys.stdin.read()
    if raw:
        return text.splitlines()
    dec = json.JSONDecoder()
    vals = []
    idx = 0
    text = text.strip()
    while idx < len(text):
        while idx < len(text) and text[idx].isspace():
            idx += 1
        if idx >= len(text):
            break
        val, end = dec.raw_decode(text, idx)
        vals.append(val)
        idx = end
    if slurp:
        return vals
    return vals[0] if vals else None


def dump(value, flags):
    if "r" in flags and isinstance(value, str):
        sys.stdout.write(value + "\n")
        return
    sep = (",", ":") if "c" in flags else None
    sys.stdout.write(json.dumps(value, ensure_ascii=False, separators=sep) + "\n")


def emit_many(values, flags):
    for v in values:
        dump(v, flags)


def build_object(items, filt, named):
    body = filt[1:-1].strip()
    obj = {}
    for part in body.split(","):
        name, _, val = part.partition(":")
        name = name.strip()
        val = val.strip()
        if val == ".":
            obj[name] = items
        elif val.startswith("$"):
            key = val[1:]
            if key not in named:
                fail("нет --arg %s" % key)
            obj[name] = named[key]
        else:
            fail("неподдержанный конструктор %s" % part)
    return obj


def main():
    flags, named, filt = parse_args(sys.argv[1:])
    f = " ".join(filt.split())

    if "n" in flags:
        data = None
    else:
        data = read_values("R" in flags, "s" in flags)

    if f.startswith("{"):
        dump(build_object(data, f, named), flags)
        return

    if f == ".":
        if "R" in flags:
            lines = data if isinstance(data, list) else [data]
            emit_many(lines, flags)
            return
        dump(data, flags)
        return

    m = re.fullmatch(r"\.files \| length", f)
    if m:
        dump(len(data.get("files") or []), flags)
        return

    m = re.fullmatch(r"\.files\[(\d+)\](?:\.(\w+))?", f)
    if m:
        idx = int(m.group(1))
        val = data.get("files") or []
        val = val[idx] if idx < len(val) else None
        if m.group(2):
            val = (val or {}).get(m.group(2))
        dump(val, flags)
        return

    if f == 'to_entries[] | "header = \\"\\(.key): \\(.value)\\""':
        for k, v in (data or {}).items():
            dump('header = "%s: %s"' % (k, v), flags)
        return

    m = re.fullmatch(r"\.files\[\]\? \| select\(\.key==\$(\w+)\) \| \.url", f)
    if m:
        want = named.get(m.group(1))
        hit = None
        for item in data.get("files") or []:
            if item.get("key") == want:
                hit = item.get("url")
                break
        if hit is not None:
            dump(hit, flags)
        return

    if f == '.copied // "dry"':
        dump(data.get("copied", "dry"), flags)
        return
    if f == '.objects // "dry"':
        dump(data.get("objects", "dry"), flags)
        return
    if f == ".conflicts[]?":
        emit_many(data.get("conflicts") or [], flags)
        return
    if f == ".objects[]?.key":
        emit_many([o.get("key") for o in (data.get("objects") or [])], flags)
        return
    if f == ".deleted // 0":
        dump(data.get("deleted", 0), flags)
        return
    if f == ".versions // 0":
        dump(data.get("versions", 0), flags)
        return
    if f == ".skipped // 0":
        dump(data.get("skipped", 0), flags)
        return

    fail("неподдержанный фильтр: %s" % f)


if __name__ == "__main__":
    main()
