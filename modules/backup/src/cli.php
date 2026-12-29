<?php
// Backup CLI entrypoint: VERB ARGS become the request the api entrypoint reads.
// Inside the mesh: kombinat module run backup -- VERB
declare(strict_types=1);

namespace Kombinat\Backup;

require __DIR__ . '/backup.php';

strict();

const USAGE = <<<'TXT'
backup: copies of this Kombinat: its databases, personal settings and module data

  status          when the last good copy was made, where the copies are, what went wrong
  now             make a copy at once (human only)
  check [NAME]    read a copy again: every sum and every database; without NAME the newest
  config          the merged config as JSON

  --json before the command prints the api entrypoint's JSON document.
  Passwords, tokens and keys are never copied. Restoring: MODULE.md.
  Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 7 forbidden,
  10 target, 11 space, 12 database, 13 unreadable, 14 damaged.

TXT;

function size_text(int $bytes): string
{
    return $bytes < 1 << 20 ? ceil($bytes / 1024) . ' KB' : number_format($bytes / (1 << 20), 1, '.', '') . ' MB';
}

function show_status(array $d): string
{
    $out = 'last good copy: ' . ($d['last'] ? "{$d['last']['at']}  {$d['last']['name']}" : ($d['known']['at'] ?? 'none')) . "\n" . "folder: {$d['target']['dir']}\n";
    $d['target']['problem'] && $out .= "folder problem: {$d['target']['problem']['message']}\n";
    $d['target']['inside'] && $out .= "the folder is inside this installation: set target.dir to one on another drive\n";
    $d['failed'] && $out .= "last attempt failed: {$d['failed']['at']}  {$d['failed']['message']}\n";
    $d['running'] && $out .= "a copy is being made\n";
    $out .= $d['daily']['enabled'] ? sprintf("daily: from %02d:00, %s\n", $d['daily']['hour'], $d['daily']['worker'] ? 'on' : 'the worker does not run') : "daily: off\n";
    $d['daily']['old_settings'] && $out .= "the worker still has old settings: stop and start the module\n";
    foreach ($d['copies'] as $c) {
        $out .= "  {$c['name']}  {$c['files']} files  " . size_text($c['bytes']) . "\n";
    }
    return $out;
}

$args = array_slice($argv, 1);
if (($args[0] ?? '') === '--') {
    array_shift($args);
}
$json = ($args[0] ?? '') === '--json' && array_shift($args);
$verb = $args[0] ?? 'help';
if (in_array($verb, ['help', '--help', '-h'], true)) {
    fwrite(STDOUT, USAGE);
    exit(0);
}
if (count($args) > ($verb === 'check' ? 2 : 1)) {
    fwrite(STDERR, "backup: too many words; see help\n");
    exit(EXIT_CODES['invalid']);
}
[$doc, $code] = respond(['op' => $verb] + (isset($args[1]) ? ['name' => $args[1]] : []));
$bad = $verb === 'check' && $doc['ok'] && !$doc['data']['good'];
if ($json) {
    fwrite(STDOUT, json_encode($doc, JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE) . "\n");
} elseif (!$doc['ok']) {
    fwrite(STDERR, "backup: {$doc['error']['message']}\n");
} else {
    $d = $doc['data'];
    fwrite(STDOUT, match ($verb) {
        'config' => json_encode($d, JSON_FLAGS) . "\n",
        'status' => show_status($d),
        'now' => $d['done'] ? "made {$d['copy']['name']}: {$d['copy']['files']} files, " . size_text($d['copy']['bytes']) . "\n" : "the copy takes longer; see status\n",
        'check' => $d['good'] ? "{$d['name']}: good, {$d['files']} files\n" : "{$d['name']}: DAMAGED\n  " . implode("\n  ", $d['bad']) . "\n",
    });
}
exit($bad ? EXIT_CODES['damaged'] : $code);
