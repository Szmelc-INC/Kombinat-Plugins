<?php
// Approvals CLI entrypoint: turns argv into the same request the api entrypoint
// reads from stdin, runs it through the same handler, and prints text
// (or, with --json, the api entrypoint's JSON document). `approvals help` lists the verbs.
// Inside the mesh: kombinat module run approvals -- VERB ARGS...
// Standalone: KOMBINAT_DATA=DIR php -f src/cli.php -- VERB ARGS...
declare(strict_types=1);

namespace Kombinat\Approvals;

require __DIR__ . '/approvals.php';

strict();

// Each verb (equal to its op): positional fields in order, and the options it takes.
const VERBS = [
    'request' => [['tier', 'title', 'detail'], ['subject', 'requester']],
    'list' => [[], ['state', 'tier', 'requester', 'subject', 'limit']],
    'show' => [['id'], []],
    'approve' => [['id'], ['reason', 'by', 'digest']],
    'reject' => [['id'], ['reason', 'by', 'digest']],
    'withdraw' => [['id'], ['reason', 'by']],
    'claim' => [['id', 'tier'], ['digest', 'by']],
];

const USAGE = <<<'TXT'
Usage: approvals [--json] VERB ARGS...
  request TIER TITLE DETAIL|- [--subject task/12] [--requester NAME]
  list [--state S] [--tier T] [--requester NAME] [--subject REF] [--limit N]
  show ID
  approve ID [--reason TEXT] [--by NAME] [--digest HEX]
  reject ID --reason TEXT [--by NAME] [--digest HEX]
  withdraw ID [--reason TEXT] [--by NAME]
  claim ID TIER --digest HEX [--by NAME]
  config      print the effective configuration as JSON
  help        print this help
Tiers: read, write, exec. States: pending, approved, rejected, withdrawn, claimed, expired.
"-" reads the detail from stdin.
Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config.

TXT;

function cli_main(array $argv): int
{
    $json = false;
    $words = [];
    $opts = [];
    $args = array_slice($argv, 1);
    $plain = false;
    for ($i = 0; $i < count($args); $i++) {
        $a = $args[$i];
        if (!$plain && $a === '--') {
            $plain = true;
        } elseif (!$plain && $a === '--json') {
            $json = true;
        } elseif (!$plain && ($a === '-h' || $a === '--help')) {
            fwrite(STDOUT, USAGE);
            return 0;
        } elseif (!$plain && str_starts_with($a, '--')) {
            $name = substr($a, 2);
            if (str_contains($name, '=')) {
                [$name, $value] = explode('=', $name, 2);
            } elseif ($i + 1 < count($args)) {
                $value = $args[++$i];
            } else {
                return usage_error("--$name needs a value");
            }
            if (array_key_exists($name, $opts)) {
                return usage_error("--$name given twice");
            }
            $opts[$name] = $value;
        } else {
            $words[] = $a;
        }
    }
    $verb = array_shift($words);
    if ($verb === null) {
        return usage_error('no verb given');
    }
    if ($verb === 'help') {
        fwrite(STDOUT, USAGE);
        return 0;
    }
    if ($verb === 'config') {
        if ($words || $opts) {
            return usage_error('config takes no arguments');
        }
        try {
            fwrite(STDOUT, json_encode(config(), JSON_FLAGS | JSON_PRETTY_PRINT) . "\n");
            return 0;
        } catch (Failure $e) {
            fwrite(STDERR, 'approvals: ' . $e->getMessage() . "\n");
            return EXIT_CODES[$e->kind];
        }
    }
    if (!isset(VERBS[$verb])) {
        return usage_error("unknown verb: $verb");
    }
    [$positional, $allowed] = VERBS[$verb];
    if (count($words) !== count($positional)) {
        return usage_error("$verb takes " . ($positional ? implode(', ', $positional) : 'no arguments'));
    }
    foreach (array_keys($opts) as $name) {
        if (!in_array($name, $allowed, true)) {
            return usage_error("$verb does not take --$name");
        }
    }
    $req = array_combine($positional, $words) + $opts;
    foreach (['id', 'limit'] as $k) {
        if (isset($req[$k]) && preg_match('/^[0-9]{1,18}$/D', $req[$k])) {
            $req[$k] = (int) $req[$k];
        }
    }
    if (($req['detail'] ?? null) === '-') {
        $req['detail'] = (string) stream_get_contents(STDIN);
    }
    [$doc, $code] = respond(['op' => $verb] + $req);
    if ($json) {
        fwrite(STDOUT, json_encode($doc, JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE) . "\n");
    } elseif ($doc['ok']) {
        fwrite(STDOUT, render($verb, $doc['data']));
    } else {
        fwrite(STDERR, 'approvals: ' . $doc['error']['message'] . "\n");
    }
    return $code;
}

function usage_error(string $why): int
{
    fwrite(STDERR, "approvals: $why\n" . USAGE);
    return EXIT_CODES['invalid'];
}

// ---- text output -------------------------------------------------------------

function render(string $verb, array $data): string
{
    if ($verb === 'list') {
        return table($data['requests']);
    }
    $r = $data['request'];
    if ($verb === 'show') {
        return show($r, $data['stamps']);
    }
    $word = ['request' => 'Request', 'approve' => 'Approved', 'reject' => 'Rejected', 'withdraw' => 'Withdrew', 'claim' => 'Claimed'][$verb];
    return "$word #{$r['id']} ({$r['tier']}, {$r['state']}): {$r['title']}\n" . ($verb === 'request' ? "digest: {$r['digest']}\n" : '');
}

function table(array $requests): string
{
    if (!$requests) {
        return "No requests.\n";
    }
    $rows = [['ID', 'STATE', 'TIER', 'REQUESTER', 'SUBJECT', 'TITLE']];
    foreach ($requests as $r) {
        $rows[] = ['#' . $r['id'], $r['state'], $r['tier'], $r['requester'], $r['subject'] ?: '-', $r['title']];
    }
    $widths = [];
    foreach ($rows as $row) {
        foreach ($row as $i => $cell) {
            $widths[$i] = max($widths[$i] ?? 0, strlen($cell));
        }
    }
    $out = '';
    foreach ($rows as $row) {
        $title = array_pop($row);
        foreach ($row as $i => $cell) {
            $out .= str_pad($cell, $widths[$i] + 2);
        }
        $out .= "$title\n";
    }
    return $out;
}

function show(array $r, array $stamps): string
{
    $out = "Request #{$r['id']}: {$r['title']}\n"
        . "state: {$r['state']} · tier: {$r['tier']} · requester: {$r['requester']} · subject: " . ($r['subject'] ?: '-') . "\n"
        . "created: {$r['created_at']}" . ($r['valid_until'] === null ? '' : " · valid until: {$r['valid_until']}") . "\n"
        . "digest: {$r['digest']}\ndetail:\n  " . str_replace("\n", "\n  ", $r['detail']) . "\n";
    if (!$stamps) {
        return $out . "stamps: none\n";
    }
    $out .= "stamps:\n";
    foreach ($stamps as $s) {
        $out .= "  {$s['created_at']} {$s['verdict']} by {$s['by']}" . ($s['reason'] === '' ? '' : ': ' . str_replace("\n", "\n    ", $s['reason'])) . "\n";
    }
    return $out;
}

exit(cli_main($argv));
