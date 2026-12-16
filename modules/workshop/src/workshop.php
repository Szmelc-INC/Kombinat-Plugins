<?php
// Workshop: the one handler behind both entrypoints. src/cli.php turns argv into a request and
// src/api.php reads one as JSON from stdin; both call respond().
// State in KOMBINAT_DATA: repo.git (bare clone of the plugins repository), installed.json (what
// the workshop put into the modules directory), drafts/NAME/{draft.json,files/}, trash/.
// The workshop changes only plugin directories it installed itself, and it never merges.
declare(strict_types=1);

namespace Kombinat\Workshop;

require __DIR__ . '/base.php';
require __DIR__ . '/remote.php';
require __DIR__ . '/scaffold.php';
require __DIR__ . '/archive.php';

// The operations with the fields each one takes; provides.api names them as workshop.<op>.
const OPS = [
    'catalog' => ['refresh', 'query'],
    'show' => ['name'],
    'install' => ['name'],
    'update' => ['name', 'overwrite'],
    'remove' => ['name', 'overwrite'],
    'create' => ['name', 'title', 'description', 'title_pl', 'description_pl', 'lang'],
    'fork' => ['name', 'from'],
    'drafts' => [],
    'files' => ['name'],
    'read' => ['name', 'path'],
    'write' => ['name', 'path', 'content', 'id', 'executable'],
    'unlink' => ['name', 'path'],
    'check' => ['name'],
    'diff' => ['name'],
    'rebase' => ['name'],
    'apply' => ['name', 'overwrite'],
    'discard' => ['name'],
    'contribute' => ['name', 'title', 'body'],
    'contributions' => [],
    'sync' => ['name'],
    'export' => ['name'],
    'import' => ['file'],
];
const REQUIRED = ['name', 'path', 'content', 'title', 'description', 'file'];
// Fields of REQUIRED that one op may leave out.
const MAY_OMIT = ['contribute' => ['title'], 'sync' => ['name']];
// Text that looks like a credential never leaves this machine.
const SECRET_RES = [
    '/\bgh[pousr]_[A-Za-z0-9]{30,}/', '/\bgithub_pat_[A-Za-z0-9_]{30,}/', '/\bAKIA[0-9A-Z]{16}\b/', '/\bxox[abprs]-[A-Za-z0-9-]{20,}/',
    '/\bsk-[A-Za-z0-9_-]{32,}/', '/-----BEGIN [A-Z ]*PRIVATE KEY-----/', '#\bhttps://(?:\w+\.)?discord(?:app)?\.com/api/webhooks/\d+/[\w-]{20,}#',
];

// respond runs one request and returns [response document, exit code].
function respond(array $req): array
{
    $op = $req['op'] ?? null;
    try {
        if (!is_string($op) || !isset(OPS[$op])) {
            fail('invalid', 'op must be one of ' . implode(', ', array_keys(OPS)));
        }
        unset($req['op']);
        foreach (array_keys($req) as $k) {
            if (!in_array($k, OPS[$op], true)) {
                fail('invalid', "$op does not take " . substr((string) $k, 0, 40));
            }
        }
        foreach (OPS[$op] as $k) {
            if (in_array($k, REQUIRED, true) && !isset($req[$k]) && !in_array($k, MAY_OMIT[$op] ?? [], true)) {
                fail('invalid', "$op needs $k");
            }
        }
        config();
        data_dir();
        if (isset($req['name'])) {
            $req['name'] = need_name($req['name']);
        }
        foreach (['refresh', 'overwrite', 'executable'] as $k) {
            if (isset($req[$k]) && !is_bool($req[$k])) {
                fail('invalid', "$k must be true or false");
            }
        }
        $fn = __NAMESPACE__ . '\\op_' . $op;
        return [['ok' => true, 'op' => $op, 'data' => locked(static function () use ($fn, $req): array {
            drop(data_dir() . '/stage'); // left over by a run that was killed
            return $fn($req);
        })], 0];
    } catch (Failure $e) {
        $code = $e->kind;
    } catch (\Throwable $e) {
        $code = 'internal';
    }
    $doc = ['ok' => false, 'op' => is_string($op) ? $op : null, 'error' => ['code' => $code, 'message' => $e->getMessage()]];
    return [$doc, EXIT_CODES[$code]];
}

// line checks one line of human text; text allows line breaks too.
function line(array $req, string $k, int $max, string $default = ''): string
{
    $v = $req[$k] ?? $default;
    if (!is_string($v) || !mb_check($v) || preg_match('/[\p{Cc}\p{Cf}\x{2028}\x{2029}]/u', $v)) {
        fail('invalid', "$k must be one line of plain text");
    }
    $v = trim($v);
    if ($v === '' || strlen($v) > $max) {
        fail('invalid', "$k must have 1 to $max bytes");
    }
    return $v;
}

function text(array $req, string $k, int $max): string
{
    $v = $req[$k] ?? '';
    if (!is_string($v) || !mb_check($v) || strlen($v) > $max || preg_match('/[^\P{Cc}\n\t]|[\p{Cf}]/u', $v)) {
        fail('invalid', "$k must be plain text of at most $max bytes");
    }
    return trim($v);
}

function mb_check(string $s): bool
{
    return preg_match('//u', $s) === 1;
}

// ---- what is installed -------------------------------------------------------

function installed(): array
{
    return read_json(data_dir() . '/installed.json');
}

function save_installed(array $all): void
{
    ksort($all, SORT_STRING);
    write_json(data_dir() . '/installed.json', $all);
}

function local_dir(string $name): string
{
    return modules_dir() . '/' . $name;
}

function exists_local(string $name): bool
{
    return file_exists(local_dir($name)) || is_link(local_dir($name));
}

// local reads what is in the modules directory under a name; null: nothing readable.
function local(string $name): ?array
{
    $dir = local_dir($name);
    if (is_link($dir) || !is_dir($dir)) {
        return null;
    }
    try {
        return read_tree($dir);
    } catch (Failure) {
        return null;
    }
}

function manifest(array $files): array
{
    $m = json_decode($files['module.json']['data'] ?? '', true, 32);
    return is_array($m) ? $m : [];
}

function version(array $manifest): string
{
    $v = $manifest['version'] ?? null;
    return is_string($v) && preg_match(VERSION_RE, $v) ? $v : '';
}

// state names how a plugin of the repository relates to the modules directory:
// available, bundled (there, but not the workshop's), installed, update, modified or own (applied from a draft).
function state(string $name, ?string $remote, array $all): array
{
    if (!exists_local($name)) {
        return ['state' => 'available'];
    }
    $files = local($name);
    $digest = $files === null ? null : digest(ids($files));
    $out = ['local_version' => $files === null ? '' : version(manifest($files)), 'differs' => $remote !== null && $digest !== $remote];
    $rec = $all[$name] ?? null;
    return ['state' => match (true) {
        $rec === null => 'bundled',
        $digest !== $rec['digest'] => 'modified',
        $remote !== null && $digest === $remote => 'installed',
        in_array($rec['source'], ['draft', 'archive'], true) => 'own',
        $remote === null => 'installed',
        default => 'update',
    }] + $out;
}

// shipped adds what a module that came with Kombinat needs to be read right: the version that
// runs here, the version of the repository's copy, and how that copy relates to it: same,
// behind (older: send this one with sync), ahead (newer: this Kombinat is older), differs (other
// content at the same version: raise the version here first) or missing.
function shipped(array $row, bool $copy): array
{
    if ($row['state'] !== 'bundled') {
        return $row;
    }
    $lv = $row['local_version'];
    $rv = $copy ? $row['version'] : '';
    $cmp = $lv !== '' && $rv !== '' ? version_compare($lv, $rv) : 0;
    $state = match (true) {
        !$copy => 'missing',
        !$row['differs'] => 'same',
        $cmp > 0 => 'behind',
        $cmp < 0 => 'ahead',
        default => 'differs',
    };
    return ['version' => $lv, 'repo_version' => $rv, 'copy' => $state] + $row;
}

function row(string $name, array $man): array
{
    $s = static fn (string $k): string => is_string($man[$k] ?? null) ? substr($man[$k], 0, 1000) : '';
    $list = static fn (mixed $v): array => is_array($v) ? array_values(array_filter($v, 'is_string')) : [];
    $ep = is_array($man['entrypoints'] ?? null) ? array_keys(array_filter($man['entrypoints'], static fn ($v) => $v === true)) : [];
    return ['name' => $name, 'title' => $s('display_name') ?: $name, 'version' => version($man), 'description' => $s('description'), 'depends' => $list($man['depends'] ?? []), 'entrypoints' => $ep];
}

// remote finds one plugin of the repository: [commit, tree or null].
function remote(string $name): array
{
    $commit = base();
    return [$commit, catalog($commit)[$name] ?? null];
}

// ---- catalog -------------------------------------------------------------------

function op_catalog(array $req): array
{
    $commit = ($req['refresh'] ?? false) ? refresh() : base();
    $query = isset($req['query']) ? mb_lower(line($req, 'query', 100)) : '';
    $rows = rows($commit);
    if ($query !== '') {
        $rows = array_filter($rows, static fn (array $r): bool => str_contains(mb_lower("{$r['name']} {$r['title']} {$r['description']}"), $query));
    }
    return ['repo' => config()['repo']['slug'], 'commit' => $commit, 'refreshed_at' => refreshed_at(), 'plugins' => array_values($rows)];
}

// rows lists the plugins of the repository at a commit and of the modules directory, by name.
function rows(string $commit): array
{
    $cat = catalog($commit);
    $want = [];
    foreach ($cat as $name => $tree) {
        if (isset($tree['module.json']) && $tree['module.json'][2] <= 65536) {
            $want[$name] = $tree['module.json'][1];
        }
    }
    $data = blobs($want);
    $all = installed();
    $rows = [];
    foreach ($cat as $name => $tree) {
        $man = isset($want[$name]) ? json_decode($data[$want[$name]], true, 32) : null;
        $r = shipped(row($name, is_array($man) ? $man : []) + ['origin' => 'repository'] + state($name, digest($tree), $all), true);
        $why = is_array($man) ? tree_problem($tree) : 'module.json is missing or damaged';
        $rows[$name] = $why === '' ? $r : $r + ['problem' => $why];
    }
    foreach (scandir(modules_dir()) as $name) {
        if (!isset($rows[$name]) && preg_match(NAME_RE, $name) && is_dir(local_dir($name))) {
            $rows[$name] = shipped(row($name, manifest(local($name) ?? [])) + ['origin' => 'local'] + state($name, null, $all), false);
        }
    }
    ksort($rows, SORT_STRING);
    return $rows;
}

// mb_lower folds ASCII and the Polish letters without the mbstring extension.
function mb_lower(string $s): string
{
    return strtr(strtolower($s), ['Ą' => 'ą', 'Ć' => 'ć', 'Ę' => 'ę', 'Ł' => 'ł', 'Ń' => 'ń', 'Ó' => 'ó', 'Ś' => 'ś', 'Ź' => 'ź', 'Ż' => 'ż']);
}

function refreshed_at(): string
{
    $f = data_dir() . '/refreshed';
    return is_file($f) ? gmdate('Y-m-d\TH:i:s\Z', filemtime($f)) : '';
}

function op_show(array $req): array
{
    $name = $req['name'];
    [$commit, $tree] = remote($name);
    $files = $tree === null ? local($name) : take($tree);
    if ($files === null) {
        fail('not_found', "no plugin $name in the repository or the modules directory");
    }
    return ['plugin' => shipped(row($name, manifest($files)) + ['origin' => $tree === null ? 'local' : 'repository'] + state($name, $tree === null ? null : digest($tree), installed()), $tree !== null) + [
        'commit' => $tree === null ? '' : $commit,
        'record' => installed()[$name] ?? null,
        'draft' => is_dir(draft_dir($name)),
        'files' => array_map(static fn (string $p, array $f): array => ['path' => $p, 'size' => strlen($f['data'])], array_keys($files), array_values($files)),
        'doc' => printable(substr($files['MODULE.md']['data'] ?? '', 0, 20000)),
    ]];
}

function printable(string $s): string
{
    return mb_check($s) ? $s : (string) preg_replace('/[^\x09\x0a\x20-\x7e]/', '?', $s);
}

// ---- validation ----------------------------------------------------------------

// problems checks a file set the way the core will and by the rules of the plugins repository.
// The core validates it on a throwaway root; no file of the plugin runs.
function problems(string $name, array $files, ?array $cat = null): array
{
    $out = [];
    foreach ($files as $path => $f) {
        $why = path_problem((string) $path);
        if ($why !== '') {
            $out[] = "$path $why";
        }
    }
    if ($out) {
        return $out;
    }
    $lim = config()['limits'];
    if (count($files) > $lim['plugin_max_files'] || array_sum(array_map(static fn (array $f): int => strlen($f['data']), $files)) > $lim['plugin_max_bytes']) {
        return ['the plugin goes over the limits (limits.*)'];
    }
    if (!preg_grep('#^tests/[A-Za-z0-9_.-]+\.sh$#', array_keys($files))) {
        $out[] = 'tests/ needs at least one .sh test';
    }
    $root = stage();
    write_tree("$root/modules/$name", $files);
    // Dependencies come along, so the core can judge them: from the modules directory, else from the repository.
    $todo = manifest($files)['depends'] ?? [];
    $seen = [$name => true];
    for ($n = 0; is_array($todo) && $todo && $n < 50; $n++) {
        $dep = array_shift($todo);
        if (!is_string($dep) || isset($seen[$dep]) || !preg_match(NAME_RE, $dep)) {
            continue;
        }
        $seen[$dep] = true;
        $df = local($dep) ?? (isset($cat[$dep]) && tree_problem($cat[$dep]) === '' ? take($cat[$dep]) : null);
        if ($df !== null) {
            write_tree("$root/modules/$dep", $df);
            array_push($todo, ...array_filter((array) (manifest($df)['depends'] ?? []), 'is_string'));
        }
    }
    $core = core_command();
    $env = ['KOMBINAT_ROOT' => $root, 'NO_COLOR' => '1'];
    [$code, , $err] = run([$core, 'module', 'check'], $env);
    if ($code !== 0) {
        foreach (explode("\n", trim($err)) as $l) {
            if (preg_match('/^\S+ ' . preg_quote($name, '/') . ': (.+)$/Du', $l, $m)) {
                $out[] = str_replace("modules/$name/", '', $m[1]);
            }
        }
        if (!$out) {
            $out[] = substr(trim($err), 0, 500) ?: 'the core refused the plugin';
        }
        return $out;
    }
    // An installed plugin stays off until a human enables it, so its default must be off.
    [$code, $cfg] = run([$core, '--json', 'config', 'show', $name], $env);
    $merged = json_decode($cfg, true, 32);
    if ($code !== 0 || ($merged['enabled'] ?? null) !== false) {
        $out[] = 'config.default.toml must say enabled = false';
    }
    foreach ($files as $path => $f) {
        if (preg_match('#\.(php|sh)$#', (string) $path, $m)) {
            $argv = $m[1] === 'php' ? [PHP_BINARY, '-n', '-l', "$root/modules/$name/$path"] : [shell_of($f['data']), '-n', "$root/modules/$name/$path"];
            [$code, $o, $e] = run($argv);
            if ($code !== 0) {
                $out[] = "$path: " . substr(trim(str_replace("$root/modules/$name/", '', $e . $o)), 0, 300);
            }
        }
    }
    return $out;
}

function shell_of(string $data): string
{
    return preg_match('/^#!.*\bbash\b/', strtok($data, "\n") ?: '') ? 'bash' : 'sh';
}

// leaks finds text that must not be published: credentials and paths of this user's home.
function leaks(array $files): array
{
    $out = [];
    $home = rtrim((string) getenv('HOME'), '/');
    foreach ($files as $path => $f) {
        foreach (SECRET_RES as $re) {
            if (preg_match($re, $f['data'])) {
                $out[] = "$path holds text that looks like a credential";
                break;
            }
        }
        if (substr_count($home, '/') >= 2 && preg_match('#' . preg_quote($home, '#') . '(?![A-Za-z0-9_-])#', $f['data'])) {
            $out[] = "$path names your home directory";
        }
    }
    return $out;
}

function need_valid(array $problems): void
{
    if ($problems) {
        fail('conflict', 'the plugin is not valid: ' . implode('; ', array_slice($problems, 0, 10)));
    }
}

// ---- install, update, remove -----------------------------------------------------

function need_depends(array $files): void
{
    $missing = array_filter((array) (manifest($files)['depends'] ?? []), static fn ($d): bool => is_string($d) && !is_dir(local_dir($d)));
    if ($missing) {
        fail('conflict', 'install first what it depends on: ' . implode(', ', $missing));
    }
}

// place puts a file set into the modules directory in one rename. What stood there moves to the
// trash and comes back if the rename fails.
function place(string $name, array $files, array $rec): void
{
    $new = stage() . '/' . $name;
    write_tree($new, $files);
    file_put_contents("$new/" . MARKER, "# Installed by the workshop module; not part of this checkout.\n*\n");
    $dir = local_dir($name);
    $all = $before = installed();
    $old = exists_local($name) ? to_trash($dir) : null;
    $all[$name] = $rec + ['digest' => digest(ids($files)), 'version' => version(manifest($files)), 'installed_at' => gmdate('Y-m-d\TH:i:s\Z')];
    save_installed($all);
    try {
        move($new, $dir);
    } catch (Failure $e) {
        save_installed($before);
        if ($old !== null) {
            move($old, $dir);
        }
        throw $e;
    }
}

// need_ours refuses every directory the workshop did not install, and hand-made changes
// unless the caller says they may go to the trash.
function need_ours(string $name, bool $overwrite): void
{
    if (!exists_local($name)) {
        fail('not_found', "$name is not installed");
    }
    $rec = installed()[$name] ?? null;
    if ($rec === null) {
        fail('conflict', "$name is not the workshop's: it came with Kombinat or was put there by hand, and the workshop leaves it alone");
    }
    $files = local($name);
    if (!$overwrite && ($files === null || digest(ids($files)) !== $rec['digest'])) {
        fail('conflict', "$name was changed by hand in the modules directory; repeat with overwrite to move that copy to the trash");
    }
}

function from_repository(string $name): array
{
    [$commit, $tree] = remote($name);
    if ($tree === null) {
        fail('not_found', "no plugin $name in the repository");
    }
    $files = take($tree);
    need_depends($files);
    need_valid(problems($name, $files));
    return [$commit, $files];
}

const NEXT = 'enable the plugin yourself; a running core sees it at once'; // decision 29

function op_install(array $req): array
{
    $name = $req['name'];
    if (exists_local($name)) {
        fail('conflict', "$name is already in the modules directory");
    }
    [$commit, $files] = from_repository($name);
    place($name, $files, ['source' => 'repository', 'commit' => $commit]);
    emit('install', $name, "installed $name " . version(manifest($files)), ['version' => version(manifest($files)), 'commit' => $commit]);
    return ['name' => $name, 'version' => version(manifest($files)), 'commit' => $commit, 'next' => NEXT];
}

function op_update(array $req): array
{
    $name = $req['name'];
    need_ours($name, $req['overwrite'] ?? false);
    [$commit, $files] = from_repository($name);
    if (installed()[$name]['digest'] === digest(ids($files)) && digest(ids(local($name) ?? [])) === digest(ids($files))) {
        fail('conflict', "$name is up to date");
    }
    $was = installed()[$name]['version'];
    place($name, $files, ['source' => 'repository', 'commit' => $commit]);
    emit('update', $name, "updated $name to " . version(manifest($files)), ['from' => $was, 'version' => version(manifest($files)), 'commit' => $commit]);
    return ['name' => $name, 'from' => $was, 'version' => version(manifest($files)), 'commit' => $commit, 'next' => 'a running core uses the new version at once; programs of the plugin that run on their own need a restart'];
}

function op_remove(array $req): array
{
    $name = $req['name'];
    need_ours($name, $req['overwrite'] ?? false);
    foreach (scandir(modules_dir()) as $o) {
        if ($o !== $name && preg_match(NAME_RE, $o) && in_array($name, (array) (manifest(local($o) ?? [])['depends'] ?? []), true)) {
            fail('conflict', "$o depends on $name");
        }
    }
    $trash = basename(to_trash(local_dir($name)));
    $all = installed();
    $was = $all[$name]['version'];
    unset($all[$name]);
    save_installed($all);
    emit('remove', $name, "removed $name", ['version' => $was, 'trash' => $trash]);
    return ['name' => $name, 'trash' => $trash, 'next' => 'run kombinat module disable before a removal next time: the core remembers the state by name'];
}

// ---- drafts ----------------------------------------------------------------------

function draft_dir(string $name): string
{
    return data_dir() . "/drafts/$name";
}

function need_draft(string $name): string
{
    if (!is_dir(draft_dir($name) . '/files')) {
        fail('not_found', "no draft $name; make one with create or fork");
    }
    return draft_dir($name) . '/files';
}

function new_draft(string $name, array $files, array $meta): void
{
    $dir = draft_dir($name);
    if (file_exists($dir)) {
        fail('conflict', "there is already a draft $name; discard it first");
    }
    write_tree("$dir/files", $files);
    write_json("$dir/draft.json", $meta + ['created_at' => gmdate('Y-m-d\TH:i:s\Z')]);
}

function meta(string $name): array
{
    return read_json(draft_dir($name) . '/draft.json') + ['origin' => 'new', 'commit' => '', 'digest' => ''];
}

function op_create(array $req): array
{
    $name = $req['name'];
    [, $tree] = remote_or_offline($name);
    if ($tree !== null || exists_local($name)) {
        fail('conflict', "$name is taken; fork it to change it, or choose another name");
    }
    $lang = $req['lang'] ?? 'shell';
    if (!in_array($lang, ['shell', 'php'], true)) {
        fail('invalid', 'lang must be shell or php');
    }
    $title = line($req, 'title', 100);
    $desc = line($req, 'description', 500);
    $titlePl = line($req, 'title_pl', 100, $title);
    $descPl = line($req, 'description_pl', 500, $desc);
    foreach ([$title, $desc, $titlePl, $descPl] as $s) {
        if (strpbrk($s, '<>@`"\\') !== false || str_contains($s, ': ') || str_contains($s, ' #')) {
            fail('invalid', 'titles and descriptions may not hold < > @ ` " \\, a colon before a blank or a # after one');
        }
    }
    new_draft($name, scaffold($name, $title, $desc, $titlePl, $descPl, $lang), ['origin' => 'new', 'commit' => '', 'digest' => '']);
    emit('create', $name, "created draft $name", ['lang' => $lang]);
    return op_files(['name' => $name]);
}

// remote_or_offline answers no tree when the repository cannot be reached: drafts work offline.
function remote_or_offline(string $name): array
{
    try {
        return remote($name);
    } catch (Failure $e) {
        if ($e->kind !== 'remote') {
            throw $e;
        }
        return ['', null];
    }
}

function op_fork(array $req): array
{
    $name = $req['name'];
    $from = $req['from'] ?? null;
    if (!in_array($from, [null, 'repository', 'local'], true)) {
        fail('invalid', 'from must be repository or local');
    }
    [$commit, $tree] = remote_or_offline($name);
    // A module that came with Kombinat is canonical here: its copy in the repository may lag.
    $shipped = exists_local($name) && !isset(installed()[$name]);
    $from ??= $tree === null || $shipped ? 'local' : 'repository';
    $files = $from === 'repository' ? ($tree === null ? null : take($tree)) : local($name);
    if ($files === null) {
        fail('not_found', "no plugin $name in the " . ($from === 'local' ? 'modules directory' : 'repository'));
    }
    new_draft($name, $files, ['origin' => $from, 'commit' => $tree === null ? '' : $commit, 'digest' => $tree === null ? '' : digest($tree)]);
    emit('fork', $name, "forked $name into a draft", ['from' => $from, 'commit' => $tree === null ? '' : $commit]);
    return op_files(['name' => $name]);
}

function op_drafts(array $req): array
{
    $rows = [];
    foreach (is_dir(data_dir() . '/drafts') ? scandir(data_dir() . '/drafts') : [] as $name) {
        if (preg_match(NAME_RE, $name) && is_dir(draft_dir($name) . '/files')) {
            $man = json_decode((string) @file_get_contents(draft_dir($name) . '/files/module.json'), true, 32);
            $rows[] = row($name, is_array($man) ? $man : []) + meta($name);
        }
    }
    return ['drafts' => $rows];
}

function op_files(array $req): array
{
    $files = read_tree(need_draft($req['name']));
    $rows = [];
    foreach ($files as $path => $f) {
        $rows[] = ['path' => (string) $path, 'size' => strlen($f['data']), 'id' => blob_id($f['data']), 'executable' => $f['x'], 'text' => mb_check($f['data']) && !str_contains($f['data'], "\0")];
    }
    return ['draft' => row($req['name'], manifest($files)) + meta($req['name']), 'files' => $rows];
}

// in_draft resolves a path inside a draft; links on the way are refused.
function in_draft(string $name, string $path): string
{
    $at = need_draft($name);
    foreach (explode('/', $path) as $seg) {
        $at .= "/$seg";
        if (is_link($at)) {
            fail('invalid', 'the path goes through a link');
        }
    }
    return $at;
}

function op_read(array $req): array
{
    $path = need_path($req['path']);
    $abs = in_draft($req['name'], $path);
    if (!is_file($abs)) {
        fail('not_found', "no file $path in the draft");
    }
    $data = filesize($abs) > config()['limits']['file_max_bytes'] ? fail('invalid', "$path goes over limits.file_max_bytes") : (string) file_get_contents($abs);
    if (!mb_check($data) || str_contains($data, "\0")) {
        fail('invalid', "$path is not text");
    }
    return ['path' => $path, 'content' => $data, 'id' => blob_id($data), 'executable' => is_executable($abs)];
}

function op_write(array $req): array
{
    $name = $req['name'];
    $path = need_path($req['path']);
    $data = $req['content'];
    $lim = config()['limits'];
    if (!is_string($data) || !mb_check($data) || str_contains($data, "\0") || strlen($data) > $lim['file_max_bytes']) {
        fail('invalid', 'content must be text within limits.file_max_bytes');
    }
    $abs = in_draft($name, $path);
    if (is_dir($abs)) {
        fail('conflict', "$path is a directory");
    }
    $old = is_file($abs) ? (string) file_get_contents($abs) : null;
    if (isset($req['id']) && $req['id'] !== ($old === null ? '' : blob_id($old))) {
        fail('conflict', "$path changed since it was read; read it again");
    }
    $files = read_tree(need_draft($name));
    unset($files[$path]);
    if (count($files) >= $lim['plugin_max_files'] || strlen($data) + array_sum(array_map(static fn (array $f): int => strlen($f['data']), $files)) > $lim['plugin_max_bytes']) {
        fail('invalid', 'the plugin would go over the limits (limits.*)');
    }
    for ($p = dirname($abs); !file_exists($p); $p = dirname($p)) {
    }
    if (!is_dir($p)) {
        fail('conflict', "$path goes through a file");
    }
    if (!is_dir(dirname($abs))) {
        mkdir(dirname($abs), 0755, true);
    }
    $x = $req['executable'] ?? ($old !== null && is_executable($abs));
    $tmp = stage() . '/f';
    file_put_contents($tmp, $data);
    chmod($tmp, $x ? 0755 : 0644);
    move($tmp, $abs);
    emit('write', $name, "wrote $path in draft $name", ['path' => $path, 'bytes' => strlen($data)]);
    return ['path' => $path, 'id' => blob_id($data), 'executable' => $x, 'created' => $old === null];
}

function op_unlink(array $req): array
{
    $path = need_path($req['path']);
    $abs = in_draft($req['name'], $path);
    if (!is_file($abs)) {
        fail('not_found', "no file $path in the draft");
    }
    $id = blob_id((string) file_get_contents($abs));
    to_trash($abs);
    $root = need_draft($req['name']);
    for ($d = dirname($abs); $d !== $root && count(scandir($d)) === 2; $d = dirname($d)) {
        rmdir($d);
    }
    emit('unlink', $req['name'], "removed $path from draft {$req['name']}", ['path' => $path, 'id' => $id]);
    return ['path' => $path];
}

function op_check(array $req): array
{
    $files = read_tree(need_draft($req['name']));
    $tree = remote_or_offline($req['name']);
    $p = problems($req['name'], $files, $tree[0] === '' ? null : catalog($tree[0]));
    return ['name' => $req['name'], 'valid' => $p === [], 'problems' => $p, 'publish_problems' => publish_problems($req['name'], $files, $tree[1])];
}

// publish_problems is what a contribution needs beyond a valid plugin.
function publish_problems(string $name, array $files, ?array $tree): array
{
    $out = leaks($files);
    $meta = meta($name);
    if ($tree === null) {
        return $out;
    }
    if ($meta['digest'] === '') {
        $out[] = "the repository already has a plugin $name this draft was not forked from; choose another name";
        return $out;
    }
    if (digest(ids($files)) === digest($tree)) {
        $out[] = 'the draft equals the repository: nothing to contribute';
        return $out;
    }
    if ($meta['digest'] !== digest($tree)) {
        $out[] = 'the repository has a newer version than the one this draft was forked from; run rebase first';
    }
    $old = version(manifest(isset($tree['module.json']) ? ['module.json' => ['data' => blobs([$tree['module.json'][1]])[$tree['module.json'][1]]]] : []));
    $new = version(manifest($files));
    if ($old !== '' && $new !== '' && version_compare($new, $old, '<=')) {
        $out[] = "raise version in module.json above $old";
    }
    return $out;
}

function op_diff(array $req): array
{
    $name = $req['name'];
    $files = read_tree(need_draft($name));
    $commit = base();
    $tree = store_tree($commit, $name, $files);
    $dir = config()['repo']['dir'] . "/$name";
    $list = [];
    $raw = explode("\0", git(['diff-tree', '-r', '-z', '--no-renames', '--name-status', $commit, $tree, '--', $dir]));
    for ($i = 0; $i + 1 < count($raw); $i += 2) {
        $list[] = ['path' => substr($raw[$i + 1], strlen($dir) + 1), 'status' => ['A' => 'added', 'M' => 'modified', 'D' => 'removed', 'T' => 'modified'][$raw[$i]] ?? 'modified'];
    }
    $text = git(['diff-tree', '-r', '-p', '--no-renames', '--no-color', '--no-ext-diff', '--no-textconv', "--relative=$dir", $commit, $tree]);
    $max = config()['limits']['diff_max_bytes'];
    return ['name' => $name, 'files' => $list, 'diff' => printable(substr($text, 0, $max)), 'truncated' => strlen($text) > $max];
}

// op_rebase brings a forked draft onto the newest version of the repository. Files both sides
// changed merge line by line; a file that does not merge stays as the draft has it and is listed.
function op_rebase(array $req): array
{
    $name = $req['name'];
    $dir = need_draft($name);
    $meta = meta($name);
    if ($meta['commit'] === '') {
        fail('conflict', "$name was not forked from the repository: there is nothing to rebase on");
    }
    $commit = refresh();
    $now = catalog($commit)[$name] ?? null;
    $was = catalog($meta['commit'])[$name] ?? null;
    if ($now === null || $was === null) {
        fail('conflict', "$name is not in the repository any more");
    }
    if (digest($now) === $meta['digest']) {
        return ['name' => $name, 'commit' => $commit, 'changed' => [], 'conflicts' => []];
    }
    [$theirs, $old, $mine] = [take($now), take($was), read_tree($dir)];
    $changed = $conflicts = [];
    $out = $mine;
    foreach (array_keys($theirs + $old + $mine) as $p) {
        [$o, $t, $m] = [$old[$p] ?? null, $theirs[$p] ?? null, $mine[$p] ?? null];
        if ($t === $o || $t === $m) {
            continue;
        }
        if ($m === $o) {
            if ($t === null) {
                unset($out[$p]);
            } else {
                $out[$p] = $t;
            }
            $changed[] = $p;
            continue;
        }
        if ($o !== null && $t !== null && $m !== null) {
            $s = stage();
            foreach (['m' => $m, 'o' => $o, 't' => $t] as $k => $f) {
                file_put_contents("$s/$k", $f['data']);
            }
            [$code, $merged] = run([config()['tools']['git'], 'merge-file', '-p', "$s/m", "$s/o", "$s/t"], ['GIT_CONFIG_NOSYSTEM' => '1', 'GIT_CONFIG_GLOBAL' => '/dev/null']);
            if ($code === 0) {
                $out[$p] = ['data' => $merged, 'x' => $t['x'] === $o['x'] ? $m['x'] : $t['x']];
                $changed[] = $p;
                continue;
            }
        }
        $conflicts[] = $p;
    }
    $new = stage() . '/files';
    write_tree($new, $out);
    $old = to_trash($dir);
    try {
        move($new, $dir);
    } catch (Failure $e) {
        move($old, $dir);
        throw $e;
    }
    write_json(draft_dir($name) . '/draft.json', ['commit' => $commit, 'digest' => digest($now)] + $meta);
    emit('rebase', $name, "rebased draft $name", ['commit' => $commit, 'changed' => count($changed), 'conflicts' => count($conflicts)]);
    return ['name' => $name, 'commit' => $commit, 'changed' => array_map('strval', $changed), 'conflicts' => array_map('strval', $conflicts)];
}

// op_apply puts a draft into the modules directory, so it can be tried on this machine.
function op_apply(array $req): array
{
    $name = $req['name'];
    $files = read_tree(need_draft($name));
    if (exists_local($name)) {
        need_ours($name, $req['overwrite'] ?? false);
    }
    need_depends($files);
    need_valid(problems($name, $files));
    place($name, $files, ['source' => 'draft', 'commit' => meta($name)['commit']]);
    emit('apply', $name, "applied draft $name", ['version' => version(manifest($files))]);
    return ['name' => $name, 'version' => version(manifest($files)), 'next' => NEXT];
}

function op_discard(array $req): array
{
    need_draft($req['name']);
    $trash = basename(to_trash(draft_dir($req['name'])));
    emit('discard', $req['name'], "discarded draft {$req['name']}", ['trash' => $trash]);
    return ['name' => $req['name'], 'trash' => $trash];
}

// ---- contribute --------------------------------------------------------------------

// op_contribute sends a draft as a pull request and stops there: whether it is merged is
// decided in the plugins repository, by a human. An open pull request of the same user for
// the same plugin gets a new commit instead of a twin.
function op_contribute(array $req, string $via = 'contribute'): array
{
    $name = $req['name'];
    $files = read_tree(need_draft($name));
    $repo = config()['repo'];
    $base = refresh();
    $cat = catalog($base);
    $tree = $cat[$name] ?? null;
    need_valid([...problems($name, $files, $cat), ...publish_problems($name, $files, $tree)]);
    $ver = version(manifest($files));
    $kind = $tree === null ? 'add' : 'update';
    $title = isset($req['title']) ? line($req, 'title', 120) : "feat($name): $kind plugin $name $ver";
    $body = text($req, 'body', 8000);

    $me = me();
    $target = push_target($me);
    $open = array_values(array_filter(my_pulls($me, 'open'), static fn (array $p): bool => $p['plugin'] === $name && strcasecmp($p['repo'], $target) === 0))[0] ?? null;
    $branch = $open['branch'] ?? "plugin/$name-" . gmdate('YmdHis');
    $url = push_url($target);
    $token = str_starts_with($url, 'https://github.com/') ? gh_token() : '';
    $parent = $base;
    if ($open !== null) {
        git(['fetch', '--quiet', '--no-tags', '--no-write-fetch-head', $url, "+refs/heads/$branch:" . PR_REF], token: $token);
        $parent = trim(git(['rev-parse', '--verify', PR_REF . '^{commit}']));
    }
    $new = store_tree($parent, $name, $files);
    if ($new === trim(git(['rev-parse', "$parent^{tree}"]))) {
        fail('conflict', 'the open pull request already has exactly this: ' . ($open['url'] ?? ''));
    }
    $who = [
        'GIT_AUTHOR_NAME' => $me['login'], 'GIT_AUTHOR_EMAIL' => "{$me['id']}+{$me['login']}@users.noreply.github.com",
        'GIT_COMMITTER_NAME' => $me['login'], 'GIT_COMMITTER_EMAIL' => "{$me['id']}+{$me['login']}@users.noreply.github.com",
    ];
    $commit = trim(git(['commit-tree', $new, '-p', $parent], "$title\n", $who));
    git(['push', '--quiet', $url, "$commit:refs/heads/$branch"], token: $token);
    if ($open === null) {
        $about = $body === '' ? (string) (manifest($files)['description'] ?? '') : $body;
        $made = gh_api('POST', "repos/{$repo['slug']}/pulls", [
            'title' => $title, 'head' => explode('/', $target)[0] . ':' . $branch, 'base' => $repo['branch'], 'maintainer_can_modify' => true,
            'body' => "## What\n\n- " . ($kind === 'add' ? "New plugin `$name` $ver" : "Plugin `$name` to $ver") . "\n\n## Why\n\n" . $about . "\n\n## Checks\n\n- [x] The core validated the plugin (`kombinat module check`)\n- [x] Off by default, no credential-shaped text, no links\n\nSent with the Kombinat workshop.\n",
        ]);
        $open = ['number' => (int) ($made['number'] ?? 0), 'url' => (string) ($made['html_url'] ?? '')];
        $first = true;
    }
    emit('contribute', $name, "sent $name $ver as pull request #{$open['number']}", ['kind' => $kind, 'via' => $via, 'version' => $ver, 'number' => $open['number'], 'commit' => $commit]);
    return ['name' => $name, 'version' => $ver, 'kind' => $kind, 'number' => $open['number'], 'url' => $open['url'], 'branch' => $branch, 'commit' => $commit, 'new' => $first ?? false];
}

function op_contributions(array $req): array
{
    return ['contributions' => my_pulls(me(), 'all')];
}

// ---- sync --------------------------------------------------------------------------

// op_sync keeps the repository's copies of the modules that came with Kombinat in step with
// them (DECISIONS.md 32). Without a name it lists every such module with its copy; with one it
// sends this machine's module as a pull request, the way contribute does, through a draft that
// goes to the trash afterwards. Only a copy that is behind or missing is sent.
function op_sync(array $req): array
{
    $base = refresh();
    $rows = array_filter(rows($base), static fn (array $r): bool => $r['state'] === 'bundled');
    if (!isset($req['name'])) {
        $pick = static fn (array $r): array => ['name' => $r['name'], 'version' => $r['version'], 'repo_version' => $r['repo_version'], 'copy' => $r['copy']];
        return ['repo' => config()['repo']['slug'], 'commit' => $base, 'modules' => array_values(array_map($pick, $rows))];
    }
    $name = $req['name'];
    $r = $rows[$name] ?? fail('not_found', "$name did not come with Kombinat here; use fork and contribute");
    $why = [
        'same' => "the repository's copy of $name equals this one: nothing to send",
        'ahead' => "the repository has $name {$r['repo_version']}, newer than {$r['version']} here: update Kombinat instead",
        'differs' => "the repository's copy of $name differs at the same version {$r['version']}: raise version in its module.json here first",
    ][$r['copy']] ?? '';
    if ($why !== '') {
        fail('conflict', $why);
    }
    $files = local($name) ?? fail('invalid', "$name cannot be read from the modules directory");
    $tree = catalog($base)[$name] ?? null;
    new_draft($name, $files, ['origin' => 'local', 'commit' => $tree === null ? '' : $base, 'digest' => $tree === null ? '' : digest($tree)]);
    try {
        return op_contribute(['name' => $name, 'body' => "The copy of `$name` {$r['version']} as it ships with Kombinat, where it is canonical."], 'sync');
    } finally {
        to_trash(draft_dir($name));
    }
}

// ---- archives ----------------------------------------------------------------------

// op_export writes a module of the modules directory, any module, as an archive into
// KOMBINAT_DATA/exports. Its own data in KOMBINAT_DATA stays behind: it may be private.
function op_export(array $req): array
{
    $name = $req['name'];
    if (!exists_local($name) || is_link(local_dir($name))) {
        fail('not_found', "$name is not a directory in the modules directory");
    }
    $files = read_tree(local_dir($name));
    $ver = version(manifest($files));
    $dir = data_dir() . '/exports';
    if (!is_dir($dir)) {
        mkdir($dir, 0700, true);
    }
    $file = "$dir/$name-" . ($ver ?: '0') . '-' . gmdate('Ymd-His') . '.tar.gz';
    if (file_put_contents($file, pack_module($name, $files)) === false) {
        fail('internal', "cannot write $file");
    }
    chmod($file, 0600);
    emit('export', $name, "exported $name $ver", ['version' => $ver, 'file' => basename($file), 'files' => count($files)]);
    return ['name' => $name, 'version' => $ver, 'file' => $file, 'size' => (int) filesize($file), 'warnings' => leaks($files)];
}

// op_import installs a module from an archive the way install does: checked first, off, and
// recorded as the workshop's own, so remove can take it back to the trash.
function op_import(array $req): array
{
    need_actor(config()['gates']['import_actors'], 'import a module archive');
    $file = $req['file'];
    if (!is_string($file) || !str_starts_with($file, '/') || str_contains($file, "\0") || strlen($file) > 4096) {
        fail('invalid', 'file must be an absolute path');
    }
    if (!is_file($file) || !is_readable($file)) {
        fail('not_found', 'no readable archive at ' . printable(substr($file, 0, 200)));
    }
    $lim = config()['limits'];
    if (filesize($file) > $lim['plugin_max_bytes'] + 2 * BLOCK * ($lim['plugin_max_files'] + 64) + 2 * BLOCK) {
        fail('invalid', 'the archive goes over the plugin limits (limits.*)');
    }
    [$name, $files] = unpack_module((string) file_get_contents($file));
    if (exists_local($name)) {
        fail('conflict', "$name is already in the modules directory; remove it first");
    }
    need_depends($files);
    need_valid(problems($name, $files));
    $ver = version(manifest($files));
    place($name, $files, ['source' => 'archive', 'commit' => '']);
    emit('import', $name, "imported $name $ver", ['version' => $ver, 'file' => basename($file)]);
    return ['name' => $name, 'version' => $ver, 'next' => NEXT];
}
