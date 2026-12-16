<?php
// Control CLI entrypoint: turns argv into the same request the api entrypoint reads from stdin,
// runs it through the same handler, and prints text (or, with --json, the same document).
// Inside the mesh: kombinat module run control -- VERB ARGS...
// Standalone: KOMBINAT_DATA=DIR php -f src/cli.php -- VERB ARGS...
declare(strict_types=1);

namespace Kombinat\Control;

require __DIR__ . '/control.php';

strict();

const USAGE = <<<'TXT'
Usage: control [--json] VERB ARGS...
Services:
  status                     the units, their state, memory and start
  start|stop|restart [UNIT]  one unit, or all of them; runs one second later
  logs UNIT [--lines N]      the newest journal lines of a unit
Processes:
  ps                         processes of the units and of programs under the root
  kill PID [--signal S]      TERM (default), INT, HUP or KILL to one of them
Debug:
  doctor                     one line per check; exit 4 when one fails
  clear-cache                remove built module entrypoints
Update:
  check                      fetch and list what is new; changes nothing
  update [--rebuild]         build, validate, fast-forward, swap programs, restart
  progress                   the state and log of the last update
Other:
  config   print the effective configuration as JSON
  help     print this help
Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 6 system.

TXT;

function cli_main(array $argv): int
{
    $json = false;
    $words = $opts = [];
    $args = array_slice($argv, 1);
    for ($i = 0; $i < count($args); $i++) {
        $a = $args[$i];
        if ($a === '--') {
            continue;
        }
        if ($a === '--json') {
            $json = true;
        } elseif ($a === '-h' || $a === '--help') {
            fwrite(STDOUT, USAGE);
            return 0;
        } elseif ($a === '--rebuild') {
            $opts['rebuild'] = true;
        } elseif ($a === '--lines' || $a === '--signal') {
            if (!isset($args[$i + 1])) {
                return usage_error("$a needs a value");
            }
            $opts[substr($a, 2)] = $args[++$i];
        } elseif (str_starts_with($a, '-')) {
            return usage_error("unknown option $a");
        } else {
            $words[] = $a;
        }
    }
    $verb = array_shift($words);
    if ($verb === 'help') {
        fwrite(STDOUT, USAGE);
        return 0;
    }
    if ($verb === 'config' && !$words && !$opts) {
        try {
            fwrite(STDOUT, json_encode(config(), JSON_FLAGS | JSON_PRETTY_PRINT) . "\n");
            return 0;
        } catch (Failure $e) {
            fwrite(STDERR, 'control: ' . $e->getMessage() . "\n");
            return EXIT_CODES[$e->kind];
        }
    }
    // Each verb: its request, how many words it takes at least and at most, its options.
    $verbs = [
        'status' => ['overview', 0, 0, []], 'start' => ['unit', 0, 1, []], 'stop' => ['unit', 0, 1, []], 'restart' => ['unit', 0, 1, []],
        'logs' => ['logs', 1, 1, ['lines']], 'ps' => ['processes', 0, 0, []], 'kill' => ['kill', 1, 1, ['signal']], 'doctor' => ['doctor', 0, 0, []],
        'clear-cache' => ['cache_clear', 0, 0, []], 'check' => ['update_check', 0, 0, []], 'update' => ['update', 0, 0, ['rebuild']], 'progress' => ['update_status', 0, 0, []],
    ];
    if ($verb === null || !isset($verbs[$verb])) {
        return usage_error($verb === null ? 'no verb given' : "unknown verb: $verb");
    }
    [$op, $min, $max, $allowed] = $verbs[$verb];
    if (count($words) < $min || count($words) > $max || array_diff(array_keys($opts), $allowed)) {
        return usage_error("wrong arguments for $verb");
    }
    $req = ['op' => $op] + $opts;
    foreach (['lines'] as $k) {
        if (isset($req[$k])) {
            $req[$k] = ctype_digit($req[$k]) ? (int) $req[$k] : $req[$k];
        }
    }
    if ($op === 'unit') {
        $req['action'] = $verb;
    }
    if ($words) {
        $req[$op === 'kill' ? 'pid' : 'unit'] = $op === 'kill' ? (ctype_digit($words[0]) && strlen($words[0]) < 10 ? (int) $words[0] : 0) : $words[0];
    }
    [$doc, $code] = respond($req);
    if ($code === 0 && $op === 'doctor' && !$doc['data']['ok']) {
        $code = EXIT_CODES['conflict'];
    }
    if ($json) {
        fwrite(STDOUT, json_encode($doc, JSON_FLAGS) . "\n");
    } elseif ($doc['ok']) {
        fwrite(STDOUT, render($op, $doc['data']));
    } else {
        fwrite(STDERR, 'control: ' . mask($doc['error']['message']) . "\n");
    }
    return $code;
}

function usage_error(string $why): int
{
    fwrite(STDERR, "control: $why\n" . USAGE);
    return EXIT_CODES['invalid'];
}

function mib(int $bytes): string
{
    return sprintf('%.1f MiB', $bytes / (1 << 20));
}

function render(string $op, array $d): string
{
    switch ($op) {
        case 'overview':
            $rows = [['UNIT', 'STATE', 'PID', 'MEMORY', 'SINCE', 'DESCRIPTION']];
            foreach ($d['units'] as $u) {
                $rows[] = [$u['name'], $u['found'] ? "{$u['active']} ({$u['sub']})" : 'not found', (string) ($u['pid'] ?: '-'), mib($u['memory']), $u['since'] ?: '-', $u['description']];
            }
            return table($rows);
        case 'unit':
            return "{$d['action']} in {$d['delay_seconds']} s: " . implode(', ', $d['units']) . "\n";
        case 'processes':
            $rows = [['PID', 'PPID', 'UNIT', 'MEMORY', 'CPU s', 'AGE s', 'COMMAND']];
            foreach ($d['processes'] as $p) {
                $rows[] = [(string) $p['pid'], (string) $p['ppid'], $p['unit'] ?: '-', mib($p['memory']), (string) $p['cpu_seconds'], (string) $p['seconds'], $p['command']];
            }
            return table($rows);
        case 'kill':
            return "sent SIG{$d['signal']} to {$d['pid']}: {$d['command']}\n";
        case 'logs':
            return $d['text'];
        case 'doctor':
            return implode('', array_map(static fn (array $c): string => ($c['ok'] === false ? '✗' : '✓') . " {$c['name']}: {$c['text']}\n", $d['checks']));
        case 'update_check':
            $out = "{$d['branch']} {$d['head']}, newest {$d['target']}: {$d['behind']} behind, {$d['ahead']} ahead\n";
            foreach ($d['commits'] as $c) {
                $out .= "  {$c['id']} {$c['subject']}\n";
            }
            foreach ($d['blocked'] as $b) {
                $out .= "blocked: $b\n";
            }
            return $out;
        case 'update':
            return "Started: {$d['from']} -> {$d['to']}. Follow it with progress.\n";
        case 'update_status':
            return "{$d['state']}: {$d['step']} ({$d['from']} -> {$d['to']}, {$d['at']})\n{$d['log']}";
    }
    return "Removed {$d['files']} files, " . mib($d['bytes']) . "\n";
}

function table(array $rows): string
{
    $widths = [];
    foreach ($rows as $row) {
        foreach ($row as $i => $cell) {
            $widths[$i] = max($widths[$i] ?? 0, strlen($cell));
        }
    }
    $out = '';
    foreach ($rows as $row) {
        $last = array_pop($row);
        foreach ($row as $i => $cell) {
            $out .= str_pad($cell, $widths[$i] + 2);
        }
        $out .= str_replace("\n", ' ', $last) . "\n";
    }
    return $out;
}

exit(cli_main($argv));
