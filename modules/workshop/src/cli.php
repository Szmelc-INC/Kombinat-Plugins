<?php
// Workshop CLI entrypoint: turns argv into the same request the api entrypoint reads from stdin,
// runs it through the same handler, and prints text (or, with --json, the api entrypoint's JSON
// document). `workshop help` lists the verbs.
// Inside the mesh: kombinat module run workshop -- VERB ARGS...
// Standalone: KOMBINAT_DATA=DIR php -f src/cli.php -- VERB ARGS...
declare(strict_types=1);

namespace Kombinat\Workshop;

require __DIR__ . '/workshop.php';

strict();

// Each verb: its op, its positional fields, its options and its switches.
const VERBS = [
    'list' => ['catalog', [], ['query'], ['refresh']],
    'search' => ['catalog', ['query'], [], ['refresh']],
    'refresh' => ['catalog', [], [], []],
    'show' => ['show', ['name'], [], []],
    'install' => ['install', ['name'], [], []],
    'update' => ['update', ['name'], [], ['overwrite']],
    'remove' => ['remove', ['name'], [], ['overwrite']],
    'create' => ['create', ['name', 'title', 'description'], ['title-pl', 'description-pl', 'lang'], []],
    'fork' => ['fork', ['name'], ['from'], []],
    'drafts' => ['drafts', [], [], []],
    'files' => ['files', ['name'], [], []],
    'read' => ['read', ['name', 'path'], [], []],
    'write' => ['write', ['name', 'path', 'content'], ['id'], ['executable']],
    'unlink' => ['unlink', ['name', 'path'], [], []],
    'check' => ['check', ['name'], [], []],
    'diff' => ['diff', ['name'], [], []],
    'rebase' => ['rebase', ['name'], [], []],
    'apply' => ['apply', ['name'], [], ['overwrite']],
    'discard' => ['discard', ['name'], [], []],
    'contribute' => ['contribute', ['name'], ['title', 'body'], []],
    'contributions' => ['contributions', [], [], []],
    'sync' => ['sync', ['name'], [], []],
    'export' => ['export', ['name'], [], []],
    'import' => ['import', ['file'], [], []],
];
// Verbs whose positional fields may all be left out.
const BARE = ['sync'];

const SWITCHES = ['refresh', 'overwrite', 'executable'];

const USAGE = <<<'TXT'
Usage: workshop [--json] VERB ARGS...
Plugins of the repository:
  list [--query TEXT] [--refresh]    plugins of the repository and of the modules directory
  search TEXT [--refresh]            the same, filtered
  refresh                            fetch the repository, then list
  show NAME                          one plugin with its files and documentation
  install NAME                       copy a plugin into the modules directory, off
  update NAME [--overwrite]          replace an installed plugin with the newest version
  remove NAME [--overwrite]          move an installed plugin to the trash
Own plugins (drafts):
  create NAME TITLE DESCRIPTION [--title-pl T] [--description-pl T] [--lang shell|php]
  fork NAME [--from repository|local]   copy a plugin into a draft to change it
  drafts | files NAME | read NAME PATH
  write NAME PATH CONTENT|- [--id BLOB] [--executable]
  unlink NAME PATH
  check NAME                         validate a draft; exit 4 when it is not valid
  diff NAME                          the draft against the repository
  rebase NAME                        bring a fork onto the newest version
  apply NAME [--overwrite]           install a draft on this machine
  discard NAME                       move a draft to the trash
Archives:
  export NAME                        write a module as NAME-VERSION-TIME.tar.gz into the data directory
  import FILE                        install a module from an archive (absolute path), off
Sharing:
  contribute NAME [--title T] [--body T]   send a draft as a pull request; never merges
  contributions                      your pull requests
  sync [NAME]                        modules that came with Kombinat and their copies in the
                                     repository; with NAME, send a copy that is behind or missing
Other:
  config   print the effective configuration as JSON
  help     print this help
"-" as CONTENT reads stdin. --overwrite moves a copy changed by hand to the trash.
Exit codes: 0 ok, 1 internal, 2 invalid, 3 not found, 4 conflict, 5 config, 6 remote.

TXT;

function cli_main(array $argv): int
{
    $json = $plain = false;
    $words = $opts = [];
    $args = array_slice($argv, 1);
    for ($i = 0; $i < count($args); $i++) {
        $a = $args[$i];
        if ($plain || !str_starts_with($a, '-') || $a === '-') {
            $words[] = $a;
        } elseif ($a === '--') {
            $plain = true;
        } elseif ($a === '--json') {
            $json = true;
        } elseif ($a === '-h' || $a === '--help') {
            fwrite(STDOUT, USAGE);
            return 0;
        } elseif (str_starts_with($a, '--')) {
            $name = substr($a, 2);
            $value = true;
            if (str_contains($name, '=')) {
                [$name, $value] = explode('=', $name, 2);
            } elseif (!in_array($name, SWITCHES, true)) {
                if ($i + 1 >= count($args)) {
                    return usage_error("--$name needs a value");
                }
                $value = $args[++$i];
            }
            if (array_key_exists($name, $opts)) {
                return usage_error("--$name given twice");
            }
            $opts[$name] = $value;
        } else {
            return usage_error("unknown option $a");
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
            fwrite(STDERR, 'workshop: ' . $e->getMessage() . "\n");
            return EXIT_CODES[$e->kind];
        }
    }
    if (!isset(VERBS[$verb])) {
        return usage_error("unknown verb: $verb");
    }
    [$op, $positional, $options, $flags] = VERBS[$verb];
    if ($words === [] && in_array($verb, BARE, true)) {
        $positional = [];
    }
    if (count($words) !== count($positional)) {
        return usage_error("$verb takes " . ($positional ? implode(', ', $positional) : 'no arguments'));
    }
    $req = ['op' => $op] + ($positional ? array_combine($positional, $words) : []);
    foreach ($opts as $name => $value) {
        if (!in_array($name, [...$options, ...$flags], true)) {
            return usage_error("$verb does not take --$name");
        }
        if (in_array($name, $flags, true) && $value !== true) {
            return usage_error("--$name takes no value");
        }
        $req[str_replace('-', '_', (string) $name)] = $value;
    }
    if ($verb === 'refresh') {
        $req['refresh'] = true;
    }
    if ($verb === 'import' && !str_starts_with((string) $req['file'], '/')) {
        return usage_error('import needs an absolute path, for example "$PWD/FILE"');
    }
    if (($req['content'] ?? null) === '-') {
        $req['content'] = (string) stream_get_contents(STDIN);
    }
    [$doc, $code] = respond($req);
    if ($code === 0 && $op === 'check' && !($doc['data']['valid'] ?? false)) {
        $code = EXIT_CODES['conflict'];
    }
    if ($json) {
        fwrite(STDOUT, json_encode($doc, JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE) . "\n");
    } elseif ($doc['ok']) {
        fwrite(STDOUT, render($op, $doc['data']));
    } else {
        fwrite(STDERR, 'workshop: ' . clean($doc['error']['message']) . "\n");
    }
    return $code;
}

function usage_error(string $why): int
{
    fwrite(STDERR, "workshop: $why\n" . USAGE);
    return EXIT_CODES['invalid'];
}

// ---- text output -------------------------------------------------------------

function render(string $op, array $d): string
{
    $next = isset($d['next']) ? "Next: {$d['next']}.\n" : '';
    switch ($op) {
        case 'catalog':
            $rows = [['NAME', 'VERSION', 'STATE', 'DESCRIPTION']];
            foreach ($d['plugins'] as $p) {
                $rows[] = [$p['name'], $p['version'] ?: '-', isset($p['problem']) ? 'broken' : $p['state'] . copy_note($p), $p['problem'] ?? $p['description']];
            }
            return ($d['plugins'] ? table($rows) : "No plugins.\n") . "{$d['repo']} at " . substr($d['commit'], 0, 12) . ", fetched {$d['refreshed_at']}\n";
        case 'show':
            $p = $d['plugin'];
            $out = "{$p['title']} ({$p['name']}) {$p['version']}\n{$p['description']}\nstate: {$p['state']} · origin: {$p['origin']} · draft: " . ($p['draft'] ? 'yes' : 'no')
                . ' · depends: ' . (implode(', ', $p['depends']) ?: '-') . ' · entrypoints: ' . (implode(', ', $p['entrypoints']) ?: '-') . "\nfiles:\n";
            foreach ($p['files'] as $f) {
                $out .= "  {$f['path']} ({$f['size']})\n";
            }
            return clean($out . "\n" . $p['doc']);
        case 'drafts':
            $rows = [['NAME', 'VERSION', 'ORIGIN', 'DESCRIPTION']];
            foreach ($d['drafts'] as $p) {
                $rows[] = [$p['name'], $p['version'] ?: '-', $p['origin'], $p['description']];
            }
            return $d['drafts'] ? table($rows) : "No drafts.\n";
        case 'create':
        case 'fork':
        case 'files':
            $rows = [['ID', 'SIZE', 'PATH']];
            foreach ($d['files'] as $f) {
                $rows[] = [substr($f['id'], 0, 12), (string) $f['size'], $f['path']];
            }
            return "Draft {$d['draft']['name']} {$d['draft']['version']} ({$d['draft']['origin']})\n" . table($rows);
        case 'read':
            return $d['content'];
        case 'write':
            return ($d['created'] ? 'Created' : 'Wrote') . " {$d['path']} ({$d['id']})\n";
        case 'unlink':
            return "Removed {$d['path']}\n";
        case 'check':
            $out = $d['valid'] ? "{$d['name']} is valid\n" : '';
            foreach ($d['problems'] as $p) {
                $out .= "problem: $p\n";
            }
            foreach ($d['publish_problems'] as $p) {
                $out .= "before contributing: $p\n";
            }
            return clean($out);
        case 'diff':
            return clean($d['files'] ? $d['diff'] : "The draft equals the repository.\n") . ($d['truncated'] ? "(cut)\n" : '');
        case 'rebase':
            return "Rebased {$d['name']}: " . count($d['changed']) . " files changed\n"
                . implode('', array_map(static fn (string $p): string => "conflict, the draft's copy kept: $p\n", $d['conflicts']));
        case 'export':
            return clean("Exported {$d['name']} {$d['version']} to {$d['file']} ({$d['size']} bytes)\n"
                . implode('', array_map(static fn (string $w): string => "warning: $w\n", $d['warnings'])));
        case 'sync':
            if (!isset($d['modules'])) {
                return render('contribute', $d);
            }
            $rows = [['NAME', 'VERSION', 'REPOSITORY', 'COPY']];
            foreach ($d['modules'] as $m) {
                $rows[] = [$m['name'], $m['version'] ?: '-', $m['repo_version'] ?: '-', $m['copy']];
            }
            $send = array_column(array_filter($d['modules'], static fn (array $m): bool => in_array($m['copy'], ['behind', 'missing'], true)), 'name');
            return ($d['modules'] ? table($rows) : "No modules came with Kombinat here.\n")
                . ($send ? 'Send a copy: workshop sync NAME (' . implode(', ', $send) . ")\n" : "Every copy is in step.\n");
        case 'contribute':
            return ($d['new'] ? 'Opened' : 'Updated') . " pull request #{$d['number']}: {$d['url']}\nNothing is merged here: the plugins repository decides.\n";
        case 'contributions':
            $rows = [['#', 'STATE', 'PLUGIN', 'URL', 'TITLE']];
            foreach ($d['contributions'] as $p) {
                $rows[] = ["#{$p['number']}", $p['state'], $p['plugin'], $p['url'], $p['title']];
            }
            return $d['contributions'] ? table($rows) : "No contributions.\n";
    }
    $word = ['install' => 'Installed', 'update' => 'Updated', 'remove' => 'Removed', 'apply' => 'Applied', 'discard' => 'Discarded', 'import' => 'Imported'][$op];
    return "$word {$d['name']}" . (isset($d['version']) ? " {$d['version']}" : '') . (isset($d['trash']) ? " (trash: {$d['trash']})" : '') . "\n$next";
}

// copy_note says, for a module that came with Kombinat, how the repository's copy relates to it.
function copy_note(array $p): string
{
    $c = $p['copy'] ?? 'same';
    return $c === 'same' ? '' : " (copy $c" . (($p['repo_version'] ?? '') !== '' ? " {$p['repo_version']}" : '') . ')';
}

// clean keeps outside text from steering the terminal.
function clean(string $s): string
{
    return (string) preg_replace('/[^\P{Cc}\n\t]|\p{Cf}/u', '?', printable($s));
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
            $out .= str_pad(clean($cell), $widths[$i] + 2);
        }
        $out .= str_replace("\n", ' ', clean($last)) . "\n";
    }
    return $out;
}

exit(cli_main($argv));
