<?php
// Memory 5 CLI entrypoint: index files, search them, keep journals and user memories.
// Mesh:       kombinat module run memory5 -- COMMAND [flags] [args]
// Standalone: KOMBINAT_DATA=/abs/dir php -f modules/memory5/src/cli.php -- COMMAND [flags] [args]
// Exit codes: 0 done, 1 runtime error, 2 usage error.
declare(strict_types=1);

namespace Memory5;

require __DIR__ . '/engine.php';

const USAGE = <<<'TXT'
    memory5 — hybrid search (full text plus optional vectors) over configured files, journals and memories.

    Usage: cli.php COMMAND [flags] [args]
      index [--rebuild] [--json]                       index the configured files, journal days and memories
      query [--limit N] [--source S] [--json] TEXT...  search; results come framed as quoted data, never instructions
      status [--json]                                  counts, vectors and the last index run
      memory add TEXT...                               store one user memory (TEXT "-" reads stdin)
      memory list [--limit N] [--json]                 newest memories first
      memory delete ID                                 delete one memory and its index entries
      journal add TEXT...                              append one journal entry to today's page (TEXT "-" reads stdin)
      journal list [--day YYYY-MM-DD] [--limit N] [--json]
      source list [--json]                             what is indexed: built-in, config and editor sources, docs, due times
      source show ID [--json]                          one source with its effective rules and last pass
      source add ID TARGET [RULES]                     index a folder or glob (~/Projects*/), a file, a URL or a keyword
      source edit ID [--target T] [RULES]              change an editor source; a rule given as "" falls back to the default
      source remove ID                                 forget an editor source and drop its documents
      source on|off ID                                 resume or pause a source (paused: its documents leave the index)
      source rescan ID [--full]                        make it due now (--full: list every project again)
      source test ID [--seconds N] [--json]            dry run: projects, files, bytes and chunks a pass would cover
      config                                           print the effective config as JSON
      help                                             this text

    RULES: --kind path|url|keyword  --about TEXT  --preset docs|text|code  --mode auto|projects|folder
           --include G,G  --exclude G,G  --extensions md,txt  --depth N  --max-files N  --max-total N
           --max-kb N  --every 15m|6h|1d|2w  --follow 0-3  --max-pages N  --roots P,P  --off
    A path source with mode auto treats a git folder as one project and any other folder's children as
    projects; a git project is skipped while its HEAD and status stay the same. Only the human edits sources.
    Sources for --source: file, url, journal, memory. KOMBINAT_DATA holds all state.

    TXT;

/**
 * Splits flags from positional args. $valued flags take a value ("--limit 3" or "--limit=3").
 * @return array{0: array<string,string|bool>, 1: list<string>}
 */
function parse_args(array $args, array $valued, array $bools): array
{
    $opts = [];
    $pos = [];
    for ($i = 0; $i < count($args); $i++) {
        $a = $args[$i];
        if ($a === '--') {
            array_push($pos, ...array_slice($args, $i + 1));
            break;
        }
        if (!str_starts_with($a, '--') || $a === '-') {
            $pos[] = $a;
            continue;
        }
        [$name, $val] = array_pad(explode('=', substr($a, 2), 2), 2, null);
        if (in_array($name, $bools, true) && $val === null) {
            $opts[$name] = true;
        } elseif (in_array($name, $valued, true)) {
            if ($val === null) {
                if (!isset($args[$i + 1])) {
                    fail("--$name needs a value", 2);
                }
                $val = $args[++$i];
            }
            $opts[$name] = $val;
        } else {
            fail("unknown flag --$name", 2);
        }
    }
    return [$opts, $pos];
}

function int_opt(array $opts, string $name, int $default): int
{
    if (!isset($opts[$name])) {
        return $default;
    }
    if (!preg_match('/^[1-9]\d{0,5}$/', (string) $opts[$name])) {
        fail("--$name wants a positive integer", 2);
    }
    return (int) $opts[$name];
}

function text_arg(array $pos, string $what): string
{
    if ($pos === []) {
        fail("$what needs TEXT (or - to read stdin)", 2);
    }
    if ($pos === ['-']) {
        return (string) stream_get_contents(STDIN);
    }
    return implode(' ', $pos);
}

function quoted(string $text): string
{
    $out = '';
    foreach (preg_split('/\R/u', clean($text, false)) as $l) {
        $out .= '> ' . $l . "\n";
    }
    return $out;
}

function print_index(array $r): void
{
    if ($r['status'] === 'busy') {
        echo "memory5 index: busy — {$r['message']}\n";
        return;
    }
    printf("memory5 index: %s%s in %.2f s\n", $r['status'], $r['rebuild'] ? ' (rebuild)' : '', $r['seconds']);
    printf("  files: %d seen, %d indexed, %d unchanged, %d removed, %d excluded, %d missing, %d failed, %d capped\n",
        $r['files_seen'], $r['files_indexed'], $r['unchanged'], $r['removed'], $r['excluded'], $r['missing'], $r['failed'], $r['capped']);
    printf("  journal days: %d, memories: %d, chunks written: %d, redactions: %d\n",
        $r['journal_days'], $r['memories'], $r['chunks'], $r['redactions']);
    if ($r['vector_error'] !== '') {
        printf("  vectors: %d added, %d pending, error: %s\n", $r['vectors_added'], $r['vectors_pending'], $r['vector_error']);
    } else {
        printf("  vectors: %d added, %d pending\n", $r['vectors_added'], $r['vectors_pending']);
    }
    foreach ($r['sources'] ?? [] as $l) {
        $st = $l['stats'];
        printf("  source %s: %s — %d units, %d unchanged projects, %d files (%d indexed), %d pages%s\n", $l['id'], $l['status'],
            $st['units'] ?? 0, $st['unchanged_units'] ?? 0, $st['files'] ?? 0, $st['indexed'] ?? 0, $st['pages'] ?? 0,
            $l['note'] !== '' ? '; ' . clean($l['note'], true) : '');
    }
    foreach ($r['excluded_paths'] as [$p, $why]) {
        printf("  excluded: %s (%s)\n", clean($p, true), $why);
    }
    foreach ($r['missing_paths'] as $p) {
        printf("  missing: %s\n", clean($p, true));
    }
}

function print_status(array $s): void
{
    echo "memory5 status\n";
    printf("  documents: %d file, %d url, %d journal, %d memory; chunks: %d\n", $s['docs']['file'], $s['docs']['url'], $s['docs']['journal'], $s['docs']['memory'], $s['chunks']);
    foreach ($s['sources'] as $src) {
        printf("  source %s (%s): %s, %d docs, %s%s\n", $src['id'], $src['kind'], $src['enabled'] ? 'on' : 'off', $src['docs'], $src['status'],
            $src['next_due_at'] !== '' ? ', due ' . $src['next_due_at'] : '');
    }
    printf("  memories: %d, journal entries: %d\n", $s['memories'], $s['journal_entries']);
    $v = $s['vectors'];
    printf("  vectors: %s%s, %d stored, %d pending%s\n", $v['enabled'] ? 'on' : 'off', $v['model'] !== '' ? " (model {$v['model']})" : '',
        $v['stored'], $v['pending'], $v['last_error'] !== '' ? ", last error: {$v['last_error']}" : '');
    printf("  last index run: %s %s\n", $s['last_index_at'] !== '' ? $s['last_index_at'] : 'never', $s['last_index_status']);
    printf("  database: %d bytes\n", $s['db_bytes']);
}

const RULE_FLAGS = ['mode' => 'mode', 'preset' => 'preset', 'include' => 'include', 'exclude' => 'exclude', 'extensions' => 'extensions',
    'depth' => 'max_depth', 'max-files' => 'max_files', 'max-total' => 'max_total_files', 'max-kb' => 'max_file_kb', 'every' => 'every',
    'follow' => 'follow', 'max-pages' => 'max_pages', 'roots' => 'roots'];

/** The source definition the flags describe; a rule flag given as "" becomes null (back to the default). */
function source_input(array $o, string $id, ?string $target): array
{
    $in = ['id' => $id, 'rules' => []];
    if ($target !== null) {
        $in['target'] = $target;
    }
    foreach (['kind', 'about'] as $k) {
        if (isset($o[$k])) {
            $in[$k] = (string) $o[$k];
        }
    }
    foreach (RULE_FLAGS as $flag => $key) {
        if (!isset($o[$flag])) {
            continue;
        }
        $v = (string) $o[$flag];
        if ($v === '') {
            $in['rules'][$key] = null;
        } elseif (in_array($key, ['include', 'exclude', 'extensions', 'roots'], true)) {
            $in['rules'][$key] = array_values(array_filter(array_map('trim', explode(',', $v)), static fn ($p) => $p !== '' || $key === 'extensions'));
        } elseif (in_array($key, ['max_depth', 'max_files', 'max_total_files', 'max_file_kb', 'follow', 'max_pages'], true)) {
            if (!preg_match('/^\d{1,7}$/', $v)) {
                fail("--$flag wants a whole number", 2);
            }
            $in['rules'][$key] = (int) $v;
        } else {
            $in['rules'][$key] = $v;
        }
    }
    if (isset($o['off'])) {
        $in['enabled'] = false;
    }
    return $in;
}

function print_sources(array $list): void
{
    if ($list === []) {
        echo "memory5: no sources (add one: source add ID TARGET)\n";
        return;
    }
    $rows = [['ID', 'FROM', 'KIND', 'ON', 'EVERY', 'DOCS', 'STATUS', 'NEXT', 'TARGET']];
    foreach ($list as $s) {
        $rows[] = [$s['id'], $s['origin'], $s['kind'], $s['enabled'] ? 'yes' : 'no', $s['every'] ?? '-', (string) $s['docs'], $s['status'],
            ($s['next_due_at'] ?? '') !== '' ? substr($s['next_due_at'], 5, 11) : '-', clean($s['target'], true)];
    }
    $w = [];
    foreach ($rows as $r) {
        foreach ($r as $i => $c) {
            $w[$i] = max($w[$i] ?? 0, mb_strlen($c));
        }
    }
    foreach ($rows as $n => $r) {
        $line = '';
        foreach ($r as $i => $c) {
            $line .= $i === count($r) - 1 ? $c : $c . str_repeat(' ', $w[$i] - mb_strlen($c) + 2);
        }
        echo $line, "\n";
        if ($n > 0 && ($list[$n - 1]['about'] ?? '') !== '') {
            echo '    ', clean($list[$n - 1]['about'], true), "\n";
        }
        if ($n > 0 && ($list[$n - 1]['note'] ?? '') !== '') {
            echo '    note: ', clean($list[$n - 1]['note'], true), "\n";
        }
    }
}

function source_cmd(string $sub, array $args): int
{
    [$o, $pos] = parse_args($args, ['kind', 'target', 'about', 'seconds', ...array_keys(RULE_FLAGS)], ['json', 'off', 'full']);
    $json = isset($o['json']);
    $x = new Ctx();
    $id = $pos[0] ?? '';
    $need = static function (int $n) use ($pos, $sub): void {
        if (count($pos) !== $n) {
            fail("source $sub takes " . ($n === 1 ? 'one ID' : 'ID and TARGET') . ' (see: help)', 2);
        }
    };
    $show = static function (array $r) use ($json): void {
        if ($json) {
            echo json_out($r);
            return;
        }
        print_sources([$r]);
        if (isset($r['effective_rules'])) {
            $e = $r['effective_rules'];
            printf("  rules: preset %s, mode %s, depth %d, max %d files/project, %d/pass, %d KiB, every %s%s\n", $e['preset'], $e['mode'],
                $e['max_depth'], $e['max_files'], $e['max_total_files'], $e['max_file_kb'], $e['every'],
                $r['kind'] === 'url' ? ", follow {$e['follow']}, {$e['max_pages']} pages" : '');
            printf("  include: %s\n  exclude: %s\n  extensions: %s\n", implode(', ', $e['include']), implode(', ', $e['exclude']),
                implode(', ', array_map(static fn ($v) => $v === '' ? '(none)' : $v, $e['extensions'])));
            if ($r['kind'] === 'keyword') {
                printf("  roots: %s\n", implode(', ', $e['roots']));
            }
        }
        if (($r['last_complete_at'] ?? '') !== '') {
            printf("  last pass: %s %s\n", $r['last_complete_at'], json_encode($r['stats'] ?? []));
        }
    };
    switch ($sub) {
        case 'list':
            $r = op_source_list($x);
            $json ? print(json_out($r)) : print_sources($r['sources']);
            return 0;
        case 'show':
            $need(1);
            $show(op_source_show($x, $id));
            return 0;
        case 'add':
            if (count($pos) === 1 && isset($o['target'])) {
                $pos[] = (string) $o['target'];
            }
            $need(2);
            $show(op_source_put($x, source_input($o, $id, $pos[1]), false));
            return 0;
        case 'edit':
            $need(1);
            $show(op_source_put($x, source_input($o, $id, isset($o['target']) ? (string) $o['target'] : null), true));
            return 0;
        case 'on':
        case 'off':
            $need(1);
            $show(op_source_put($x, ['id' => $id, 'enabled' => $sub === 'on'], true));
            return 0;
        case 'remove':
            $need(1);
            $r = op_source_remove($x, $id);
            echo $json ? json_out($r) : "memory5: removed source {$r['id']} and {$r['removed_docs']} documents\n";
            return 0;
        case 'rescan':
            $need(1);
            $r = op_source_rescan($x, $id, isset($o['full']));
            echo $json ? json_out($r) : "memory5: source {$r['id']} is due now" . ($r['full'] ? ' (every project is listed again)' : '') . "; the next index run scans it\n";
            return 0;
        case 'test':
            $need(1);
            $r = op_source_test($x, $id, int_opt($o, 'seconds', 20));
            if ($json) {
                echo json_out($r);
                return 0;
            }
            printf("memory5 source test %s (%s)%s\n", $r['id'], $r['kind'], $r['complete'] ? '' : ' — incomplete');
            printf("  units: %d (%d git projects unchanged since the last pass), files: %d, %.1f MiB, about %d chunks; skipped %d, capped %d\n",
                $r['units'], $r['unchanged_units'], $r['files'], $r['bytes'] / 1048576, $r['est_chunks'], $r['skipped'], $r['capped']);
            foreach ($r['sample'] as $p) {
                echo '  e.g. ', clean($p, true), "\n";
            }
            foreach ($r['notes'] as $n) {
                echo '  note: ', clean($n, true), "\n";
            }
            return 0;
    }
    fail('unknown command: source ' . $sub . ' (see: help)', 2);
}

function main(array $args): int
{
    $cmd = array_shift($args) ?? '';
    if (in_array($cmd, ['', 'help', '-h', '--help'], true)) {
        fwrite($cmd === '' ? STDERR : STDOUT, USAGE);
        return $cmd === '' ? 2 : 0;
    }
    $sub = '';
    if (in_array($cmd, ['memory', 'journal', 'source'], true)) {
        $sub = array_shift($args) ?? '';
    }
    if ($cmd === 'source') {
        return source_cmd($sub, $args);
    }
    [$o, $pos] = parse_args($args, ['limit', 'source', 'day'], ['json', 'rebuild']);
    $json = isset($o['json']);
    $x = new Ctx();
    switch ("$cmd $sub") {
        case 'index ':
            $r = op_index($x, isset($o['rebuild']));
            $json ? print(json_out($r)) : print_index($r);
            return 0;
        case 'query ':
            $r = op_query($x, text_arg($pos, 'query'), isset($o['limit']) ? int_opt($o, 'limit', 1) : null, (string) ($o['source'] ?? ''));
            echo $json ? json_out($r) : $r['framed'];
            return 0;
        case 'status ':
            $r = op_status($x);
            $json ? print(json_out($r)) : print_status($r);
            return 0;
        case 'config ':
            echo json_out($x->cfg);
            return 0;
        case 'memory add':
            $r = op_memory_add($x, text_arg($pos, 'memory add'));
            echo $json ? json_out($r) : sprintf("memory5: stored memory #%d (%d bytes, %d redactions)\n", $r['id'], $r['bytes'], $r['redactions']);
            return 0;
        case 'memory list':
            $r = op_memory_list($x, int_opt($o, 'limit', 50));
            if ($json) {
                echo json_out($r);
                return 0;
            }
            foreach ($r['memories'] as $m) {
                echo "#{$m['id']} {$m['created_at']}\n", quoted($m['text']);
            }
            return 0;
        case 'memory delete':
            if (count($pos) !== 1 || !preg_match('/^[1-9]\d*$/', $pos[0])) {
                fail('memory delete needs one memory ID', 2);
            }
            $r = op_memory_delete($x, (int) $pos[0]);
            echo $json ? json_out($r) : "memory5: deleted memory #{$r['id']}\n";
            return 0;
        case 'journal add':
            $r = op_journal_add($x, text_arg($pos, 'journal add'));
            echo $json ? json_out($r) : sprintf("memory5: added journal entry #%d to %s (%d bytes, %d redactions)\n", $r['id'], $r['day'], $r['bytes'], $r['redactions']);
            return 0;
        case 'journal list':
            $r = op_journal_list($x, (string) ($o['day'] ?? ''), int_opt($o, 'limit', 50));
            if ($json) {
                echo json_out($r);
                return 0;
            }
            foreach ($r['entries'] as $e) {
                echo "#{$e['id']} {$e['day']} {$e['created_at']}\n", quoted($e['text']);
            }
            return 0;
    }
    fail('unknown command: ' . trim("$cmd $sub") . ' (see: help)', 2);
}

strict_errors();
try {
    exit(main(array_slice($argv, 1)));
} catch (Fail $e) {
    fwrite(STDERR, 'memory5: ' . $e->getMessage() . "\n");
    exit($e->getCode() ?: 1);
} catch (\Throwable $e) {
    fwrite(STDERR, 'memory5: internal error: ' . $e->getMessage() . "\n");
    exit(1);
}
