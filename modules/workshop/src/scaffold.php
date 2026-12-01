<?php
// Workshop scaffold: the files of a new plugin, the Ultimate Module Format filled in far
// enough to pass `kombinat module check` and its own test at once.
declare(strict_types=1);

namespace Kombinat\Workshop;

// scaffold answers the file set of a new plugin with a shell or PHP cli entrypoint.
function scaffold(string $name, string $title, string $description, string $titlePl, string $descriptionPl, string $lang): array
{
    $json = static fn (array $v): string => json_encode($v, JSON_FLAGS | JSON_PRETTY_PRINT) . "\n";
    $manifest = [
        'name' => $name, 'display_name' => $title, 'version' => '0.1.0', 'description' => $description, 'depends' => [],
        'provides' => ['api' => [], 'events' => ["$name.ran"], 'capabilities' => [], 'config' => ['enabled', 'module.greeting']],
        'entrypoints' => ['api' => false, 'cli' => true, 'ui' => false, 'worker' => false],
        'locales' => ['en', 'pl'],
    ];
    $pack = static fn (string $t, string $d): string => $json(["module.$name.title" => $t, "module.$name.description" => $d]);
    $vars = [
        '@NAME@' => $name, '@TITLE@' => $title, '@DESC@' => $description,
        '@FILE@' => $lang === 'php' ? 'cli.php' : 'cli.sh', '@RUN@' => $lang === 'php' ? 'php -f' : 'sh',
        '@NEEDS@' => $lang === 'php' ? 'PHP 8.1 or newer' : 'a POSIX `sh`',
    ];
    $fill = static fn (string $s): string => strtr($s, $vars);
    $files = [
        'module.json' => $json($manifest),
        'locales/en.json' => $pack($title, $description),
        'locales/pl.json' => $pack($titlePl, $descriptionPl),
        'config.default.toml' => $fill(S_CONFIG),
        'MODULE.md' => $fill(S_MODULE),
        'SKILL.md' => $fill(S_SKILL),
        'ASSERTIONS.md' => $fill(S_ASSERTIONS),
        'tests/' . $name . '.sh' => $fill(S_TEST),
        'ui/.gitkeep' => '',
    ];
    $files['src/' . $vars['@FILE@']] = $fill($lang === 'php' ? S_PHP : S_SHELL);
    ksort($files, SORT_STRING);
    return array_map(static fn (string $d): array => ['data' => $d, 'x' => false], $files);
}

const S_CONFIG = <<<'T'
# @NAME@ — exhaustive defaults.
# Every key the code reads appears here (no hidden state); runtime values come from the core config store.

# boolean — whether the module is on before any `kombinat module enable` or `disable` ran. Plugins stay off until a human enables them.
enabled = false

[module]
# string — the line the run prints.
greeting = "Hello from @NAME@"

T;

const S_MODULE = <<<'T'
# @TITLE@
> @DESC@ Version 0.1.0; entrypoints: cli.

## How it works
- Input: none.
- Processing: the cli entrypoint `src/@FILE@` reads `module.greeting`.
- Output: the greeting on stdout, exit code 0.
- Mesh: `kombinat module run @NAME@` or `POST /api/modules/@NAME@/run`; each run emits `@NAME@.ran`.
- Tests: `tests/@NAME@.sh`.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `module.greeting` (string, default `Hello from @NAME@`) — the line the run prints.

## Setup
- Prerequisites: @NEEDS@.
- Enable: `kombinat module enable @NAME@`.
- Verify: `kombinat module run @NAME@` prints the greeting.

## Agent setup
You operate the @TITLE@ plugin. You may run `kombinat module run @NAME@`. `ASSERTIONS.md` lists the invariants.

T;

const S_SKILL = <<<'T'
---
name: @NAME@
description: @DESC@ Use when asked to run @NAME@.
license: MIT
---

# @TITLE@ — agent capability
> One capability per skill: what an agent may ask this module to do, and the exact calls that do it.

1. Run: `kombinat module run @NAME@`; exit code 0 means it worked. Logs `@NAME@.ran`.
2. Boundaries: it takes no input and changes nothing. `ASSERTIONS.md` lists the invariants.

T;

const S_ASSERTIONS = <<<'T'
# @TITLE@ — assertions
> Deterministic invariants that gate every state-changing action. An action that fails an assertion is rejected, logged as an event, and the core stays up.

- Precondition: `enable` and `start` are rejected unless `kombinat module check` reports `@NAME@` valid.
- Invariant: a run prints one line and writes nothing but its event; check: `@RUN@ src/@FILE@` prints the greeting and exits 0.
- Fallback: on assertion failure — the call returns an error and no state changes.

T;

const S_SHELL = <<<'T'
#!/bin/sh
# @NAME@ cli entrypoint.
# Standalone: sh src/cli.sh
set -eu

printf '%s\n' "${KOMBINAT_CFG_MODULE_GREETING:-Hello from @NAME@}"

# The event carries no outside text, so it needs no JSON escaping.
if [ -n "${KOMBINAT_EVENTS:-}" ]; then
  printf '%s\n' '{"action":"@NAME@.ran","summary":"ran once"}' >>"$KOMBINAT_EVENTS"
fi

T;

const S_PHP = <<<'T'
<?php
// @NAME@ cli entrypoint.
// Standalone: php -f src/cli.php
declare(strict_types=1);

$greeting = getenv('KOMBINAT_CFG_MODULE_GREETING');
echo $greeting === false ? 'Hello from @NAME@' : $greeting, "\n";

$events = getenv('KOMBINAT_EVENTS');
if (is_string($events) && $events !== '') {
    file_put_contents($events, json_encode(['action' => '@NAME@.ran', 'summary' => 'ran once']) . "\n", FILE_APPEND);
}

T;

const S_TEST = <<<'T'
#!/usr/bin/env bash
# @NAME@ tests: standalone, then inside the mesh. KOMBINAT_BIN is the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
fail() { printf '✗ @NAME@: %s\n' "$*" >&2; exit 1; }

[[ $(@RUN@ "$here/src/@FILE@") == "Hello from @NAME@" ]] || fail "standalone run"

mkdir -p "$root/modules"
cp -R "$here" "$root/modules/@NAME@"
"$bin" module check >/dev/null 2>&1 || fail "module check"
"$bin" module enable @NAME@ >/dev/null 2>&1
[[ $("$bin" module run @NAME@) == "Hello from @NAME@" ]] || fail "mesh run"
log=$("$bin" --json log --tail 2)
[[ $(jq -r '[.[].action] | join(",")' <<<"$log") == "@NAME@.ran,core.module.run" ]] || fail "events: $log"
printf '✓ @NAME@: tests passed\n'

T;
