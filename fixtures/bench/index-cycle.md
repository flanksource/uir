---
cwd: ../..
exec: bash
codeBlocks: [bash]
timeout: 10m
---

# Open a database and index one checkout cold, unchanged and changed

`make fixture-index-cycle` builds `.bin/uir` and runs this file with `gavel fixtures --benchmark`, which records each command's duration (with `--profile`, its CPU, memory and disk I/O) in `.gavel/benchmarks/fixtures/`. Pass `GAVEL_FLAGS='--baseline <report> --max-deviation-pct 20'` to fail a command that regressed against a saved report.

The commands run in order against one SQLite database, `.tmp/bench-index-cycle/uir.db`, which the first command deletes. They measure what every test and every CLI call pays to open the database, and what indexing a checkout costs on each path the indexer can take:

1. a fresh database, which the migrations create;
2. the migrated database again, which drift detection inspects and finds unchanged;
3. a cold index of a 20-package, 115-file module whose packages import each other in a chain;
4. the same unchanged checkout, which the checkpoint answers without discovery or parsing;
5. one edited file, which takes the normal indexing path and parses only that file.

### command: Prepare the checkout

```bash
cd "$(git rev-parse --show-toplevel)"
bench=.tmp/bench-index-cycle
mkdir -p "$bench/app"
rm -f "$bench/uir.db" "$bench/uir.db-wal" "$bench/uir.db-shm"
cd "$bench/app"
printf 'module example.org/benchapp\n\ngo 1.26\n' > go.mod
mkdir -p p1
printf 'package p1\n\n// Value1 starts the import chain.\nfunc Value1() int { return 1 }\n' > p1/p1.go
previous=1
for package in $(seq 2 20); do
  mkdir -p "p$package"
  for file in $(seq 1 5); do
    printf 'package p%s\n\nimport "example.org/benchapp/p%s"\n\n// Value%s_%s reads the previous package.\nfunc Value%s_%s() int { return p%s.Value%s() + %s }\n' \
      "$package" "$previous" "$package" "$file" "$package" "$file" "$previous" "$previous" "$file" > "p$package/f$file.go"
  done
  printf 'package p%s\n\n// Value%s is what the next package reads.\nfunc Value%s() int { return Value%s_1() }\n' "$package" "$package" "$package" "$package" > "p$package/value.go"
  previous=$package
done
git init -q
git add go.mod p1 $(seq -f 'p%g' 2 20)
git -c user.name=bench -c user.email=bench@example.org commit -qm corpus --allow-empty
env -u GOWORK go build ./...
echo '{"files": '"$(git ls-files '*.go' | wc -l | tr -d ' ')"'}'
```

- cel: dyn(json).files == 115

### command: Open a fresh database

```bash
cd "$(git rev-parse --show-toplevel)"
UIR_DSN="$PWD/.tmp/bench-index-cycle/uir.db" .bin/uir --format json info
```

- cel: dyn(json).database_type == "SQLite" && dyn(json).database_size_bytes > 0

### command: Reopen the migrated database

```bash
cd "$(git rev-parse --show-toplevel)"
UIR_DSN="$PWD/.tmp/bench-index-cycle/uir.db" .bin/uir --format json info
```

- cel: dyn(json).database_type == "SQLite"

### command: Index the checkout cold

```bash
cd "$(git rev-parse --show-toplevel)"
UIR_DSN="$PWD/.tmp/bench-index-cycle/uir.db" env -u GOWORK .bin/uir --format json add .tmp/bench-index-cycle/app
```

- cel: dyn(json).results.exists(m, m.root_key == "example.org/benchapp" && m.parsed_files == 115 && !m.unchanged)

### command: Index the unchanged checkout

```bash
cd "$(git rev-parse --show-toplevel)"
UIR_DSN="$PWD/.tmp/bench-index-cycle/uir.db" env -u GOWORK .bin/uir --format json add .tmp/bench-index-cycle/app
```

- cel: dyn(json).results.exists(m, m.root_key == "example.org/benchapp" && m.parsed_files == 0 && m.unchanged)

### command: Index one edited file

```bash
cd "$(git rev-parse --show-toplevel)"
printf 'package p20\n\nimport "example.org/benchapp/p19"\n\n// Value20_5 reads the previous package twice.\nfunc Value20_5() int { return p19.Value19() * 2 }\n' > .tmp/bench-index-cycle/app/p20/f5.go
UIR_DSN="$PWD/.tmp/bench-index-cycle/uir.db" env -u GOWORK .bin/uir --format json add .tmp/bench-index-cycle/app
```

- cel: dyn(json).results.exists(m, m.root_key == "example.org/benchapp" && m.parsed_files == 1 && !m.unchanged)
