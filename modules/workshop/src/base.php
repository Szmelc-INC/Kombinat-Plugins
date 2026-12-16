<?php
// Workshop base: failures, config, processes without a shell, file sets and their digests.
declare(strict_types=1);

namespace Kombinat\Workshop;

const JSON_FLAGS = JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR;
// Exit code per failure kind, shared by the CLI and the api entrypoint.
const EXIT_CODES = ['internal' => 1, 'invalid' => 2, 'not_found' => 3, 'conflict' => 4, 'config' => 5, 'remote' => 6, 'forbidden' => 7];
const NAME_RE = '/^[a-z][a-z0-9]*(-[a-z0-9]+)*$/D';
const NAME_MAX = 64;
const SEGMENT_RE = '/^[A-Za-z0-9_.][A-Za-z0-9_.-]*$/D';
const PATH_MAX = 200;
const VERSION_RE = '/^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/D';
// The marker the workshop adds to every directory it installs, so a checkout of the
// core never shows an installed plugin as an untracked change. Never part of a plugin.
const MARKER = '.gitignore';

// The defaults mirror config.default.toml; tests/workshop.sh checks that they match.
const DEFAULTS = [
    'enabled' => false,
    'repo' => ['slug' => 'Szmelc-INC/Kombinat-Plugins', 'url' => '', 'branch' => 'main', 'dir' => 'modules'],
    'modules' => ['dir' => ''],
    'core' => ['command' => ''],
    'tools' => ['git' => 'git', 'gh' => 'gh', 'token_file' => '', 'find_session' => true],
    'limits' => ['budget_seconds' => 25, 'file_max_bytes' => 262144, 'plugin_max_bytes' => 4194304, 'plugin_max_files' => 300, 'diff_max_bytes' => 200000],
    'gates' => ['import_actors' => ['cli', 'web', 'tui']],
];

final class Failure extends \RuntimeException
{
    public function __construct(public readonly string $kind, string $message)
    {
        parent::__construct($message);
    }
}

function fail(string $kind, string $message): never
{
    throw new Failure($kind, $message);
}

// strict turns every PHP warning into an exception, so nothing but the answer reaches stdout.
function strict(): void
{
    error_reporting(E_ALL);
    ini_set('display_errors', 'stderr');
    set_error_handler(static function (int $no, string $msg, string $file, int $line): bool {
        if (!(error_reporting() & $no)) {
            return false;
        }
        throw new \ErrorException($msg, 0, $no, $file, $line);
    });
}

// ---- config ----------------------------------------------------------------

// config merges KOMBINAT_CONFIG over the defaults and validates every key the code reads.
function config(): array
{
    static $done = null;
    if ($done !== null) {
        return $done;
    }
    $cfg = DEFAULTS;
    $raw = getenv('KOMBINAT_CONFIG');
    if (is_string($raw) && $raw !== '') {
        try {
            $in = json_decode($raw, true, 32, JSON_THROW_ON_ERROR);
        } catch (\JsonException $e) {
            fail('config', 'KOMBINAT_CONFIG is not JSON: ' . $e->getMessage());
        }
        if (!is_array($in)) {
            fail('config', 'KOMBINAT_CONFIG must be a JSON object');
        }
        foreach ($in as $k => $v) {
            $cfg[$k] = is_array($v) && is_array($cfg[$k] ?? null) ? array_replace($cfg[$k], $v) : $v;
        }
    }
    foreach (['repo', 'modules', 'core', 'tools', 'limits', 'gates'] as $t) {
        if (!is_array($cfg[$t] ?? null)) {
            fail('config', "$t must be a table");
        }
    }
    $str = static function (string $t, string $k, string $re, string $want) use ($cfg): void {
        $v = $cfg[$t][$k] ?? null;
        if (!is_string($v) || !preg_match($re, $v)) {
            fail('config', "$t.$k must be $want");
        }
    };
    $abs = '#^(|/[^\x00-\x1f]+)$#D';
    $str('repo', 'slug', '#^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$#D', 'OWNER/NAME of a GitHub repository');
    $str('repo', 'url', '#^(|https://[A-Za-z0-9._~/:-]+|/[^\x00-\x1f]+)$#D', 'empty, an https URL or an absolute path');
    $str('repo', 'branch', '#^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$#D', 'a branch name');
    $str('repo', 'dir', '#^[a-z][a-z0-9-]{0,40}$#D', 'one lowercase directory name');
    $str('modules', 'dir', $abs, 'empty or an absolute path');
    $str('core', 'command', $abs, 'empty or an absolute path');
    $str('tools', 'git', '#^[A-Za-z0-9_./][A-Za-z0-9_./-]*$#D', 'a program name or path');
    $str('tools', 'gh', '#^[A-Za-z0-9_./][A-Za-z0-9_./-]*$#D', 'a program name or path');
    $str('tools', 'token_file', $abs, 'empty or an absolute path');
    if (!is_bool($cfg['tools']['find_session'] ?? null)) {
        fail('config', 'tools.find_session must be true or false');
    }
    $actors = $cfg['gates']['import_actors'] ?? null;
    if (!is_array($actors) || !array_is_list($actors)) {
        fail('config', 'gates.import_actors must be a list of actor names');
    }
    foreach ($actors as $a) {
        if (!is_string($a) || !preg_match('/^[a-z][a-z0-9:-]{0,63}$/D', $a)) {
            fail('config', 'gates.import_actors must be a list of actor names');
        }
    }
    $ranges = [
        'budget_seconds' => [5, 600], 'file_max_bytes' => [1024, 400000], 'plugin_max_bytes' => [1024, 33554432],
        'plugin_max_files' => [10, 2000], 'diff_max_bytes' => [1000, 400000],
    ];
    foreach ($ranges as $k => [$min, $max]) {
        $v = $cfg['limits'][$k] ?? null;
        if (!is_int($v) || $v < $min || $v > $max) {
            fail('config', "limits.$k must be an integer from $min to $max");
        }
    }
    return $done = $cfg;
}

function data_dir(): string
{
    $dir = getenv('KOMBINAT_DATA');
    if (!is_string($dir) || $dir === '' || $dir[0] !== '/' || !is_dir($dir)) {
        fail('config', 'KOMBINAT_DATA must name an existing directory (absolute path): run through kombinat, or set it to run standalone');
    }
    return rtrim($dir, '/');
}

function modules_dir(): string
{
    $dir = config()['modules']['dir'] ?: dirname(__DIR__, 2);
    if (!is_dir($dir)) {
        fail('config', 'modules.dir is not a directory');
    }
    return rtrim($dir, '/');
}

function core_command(): string
{
    $bin = config()['core']['command'] ?: dirname(modules_dir()) . '/bin/kombinat';
    if (!is_file($bin) || !is_executable($bin)) {
        fail('config', "the core binary is missing ($bin); run make build or set core.command: without it nothing can be validated");
    }
    return $bin;
}

// ---- processes -------------------------------------------------------------

// run executes argv without a shell inside the time left of this run's budget.
// It answers [exit code, stdout, stderr].
function run(array $argv, array $env = [], string $stdin = ''): array
{
    static $deadline = null;
    $deadline ??= microtime(true) + config()['limits']['budget_seconds'];
    $base = ['LANG' => 'C.UTF-8', 'LC_ALL' => 'C.UTF-8'];
    foreach (['PATH', 'HOME', 'TMPDIR'] as $k) {
        $v = getenv($k);
        if (is_string($v)) {
            $base[$k] = $v;
        }
    }
    $pipes = [];
    try {
        $p = proc_open($argv, [['pipe', 'r'], ['pipe', 'w'], ['pipe', 'w']], $pipes, data_dir(), $env + $base);
    } catch (\ErrorException) {
        $p = false;
    }
    if (!is_resource($p)) {
        fail('config', 'cannot run ' . basename($argv[0]) . ': is it installed?');
    }
    $open = $pipes;
    foreach ($open as $pipe) {
        stream_set_blocking($pipe, false);
    }
    $stop = static function (string $why) use ($p, $argv): never {
        proc_terminate($p, 9);
        proc_close($p);
        fail('remote', basename($argv[0]) . ' ' . $why);
    };
    $out = [1 => '', 2 => ''];
    while (isset($open[1]) || isset($open[2])) {
        if (isset($open[0]) && $stdin === '') {
            fclose($open[0]);
            unset($open[0]);
        }
        $left = $deadline - microtime(true);
        if ($left <= 0) {
            $stop('did not finish in time (limits.budget_seconds)');
        }
        $r = array_values(array_intersect_key($open, $out));
        $w = isset($open[0]) ? [$open[0]] : [];
        $e = null;
        stream_select($r, $w, $e, 0, (int) min(200000, $left * 1e6 + 1));
        if ($w) {
            $n = @fwrite($open[0], substr($stdin, 0, 65536));
            $stdin = $n === false ? '' : substr($stdin, $n); // false: the child closed its input
        }
        foreach ([1, 2] as $i) {
            if (!isset($open[$i])) {
                continue;
            }
            $chunk = (string) fread($open[$i], 1 << 16);
            $out[$i] .= $chunk;
            if ($chunk === '' && feof($open[$i])) {
                fclose($open[$i]);
                unset($open[$i]);
            }
        }
        if (strlen($out[1]) + strlen($out[2]) > 64 << 20) {
            $stop('answered too much');
        }
    }
    if (isset($open[0])) {
        fclose($open[0]);
    }
    return [proc_close($p), $out[1], $out[2]];
}

// ---- files -----------------------------------------------------------------
// A file set is [path => ['data' => bytes, 'x' => executable]], sorted by path.

function need_name(mixed $v): string
{
    if (!is_string($v) || strlen($v) > NAME_MAX || !preg_match(NAME_RE, $v) || $v === 'core') {
        fail('invalid', 'name must be a kebab-case plugin name');
    }
    return $v;
}

// path_problem says why a path may not be part of a plugin; '' means it may.
function path_problem(string $path): string
{
    if ($path === '' || strlen($path) > PATH_MAX) {
        return 'is empty or too long';
    }
    foreach (explode('/', $path) as $seg) {
        if ($seg === '.' || $seg === '..' || !preg_match(SEGMENT_RE, $seg)) {
            return 'holds a part that is not letters, digits, dot, underscore or hyphen';
        }
        $low = strtolower($seg);
        if (str_starts_with($low, '.git') && $low !== '.gitkeep') {
            return 'is reserved for git';
        }
        if ($low === 'secrets' || str_starts_with($low, '.env')
            || preg_match('/\.(pem|key|p12|pfx|kdbx|db|db-wal|db-shm|sqlite|sqlite-wal|sqlite-shm|local\.toml|local\.json)$/', $low)
            || preg_match('/^(id_(rsa|dsa|ecdsa|ed25519)|credentials\.json$|\.netrc$|\.npmrc$)/', $low)) {
            return 'looks like a secret, a database or a personal override';
        }
    }
    return '';
}

function need_path(mixed $v): string
{
    if (!is_string($v)) {
        fail('invalid', 'path must be a string');
    }
    $why = path_problem($v);
    if ($why !== '') {
        fail('invalid', 'path ' . $why);
    }
    return $v;
}

function blob_id(string $data): string
{
    return sha1('blob ' . strlen($data) . "\0" . $data);
}

// ids names the content of a file set the way git does: [path => [mode, blob id]].
function ids(array $files): array
{
    return array_map(static fn (array $f): array => [$f['x'] ? '100755' : '100644', blob_id($f['data'])], $files);
}

// digest names the exact content of a plugin: paths, executable bits and blob ids.
function digest(array $ids): string
{
    ksort($ids, SORT_STRING);
    $s = '';
    foreach ($ids as $path => $e) {
        $s .= "{$e[0]} {$e[1]} $path\n";
    }
    return hash('sha256', $s);
}

// read_tree reads a plugin directory; links and special files are refused.
function read_tree(string $dir): array
{
    $lim = config()['limits'];
    $files = [];
    $total = 0;
    $walk = static function (string $sub) use (&$walk, &$files, &$total, $dir, $lim): void {
        foreach (scandir($sub === '' ? $dir : "$dir/$sub") as $n) {
            if ($n === '.' || $n === '..' || ($sub === '' && $n === MARKER)) {
                continue;
            }
            $rel = $sub === '' ? $n : "$sub/$n";
            $abs = "$dir/$rel";
            if (is_link($abs)) {
                fail('invalid', "$rel is a link; a plugin holds plain files only");
            }
            $why = path_problem($rel);
            if ($why !== '') {
                fail('invalid', "$rel $why");
            }
            if (is_dir($abs)) {
                $walk($rel);
                continue;
            }
            if (!is_file($abs)) {
                fail('invalid', "$rel is not a plain file");
            }
            $size = filesize($abs);
            $total += $size;
            if ($size > $lim['file_max_bytes'] || $total > $lim['plugin_max_bytes'] || count($files) >= $lim['plugin_max_files']) {
                fail('invalid', "$rel goes over the plugin limits (limits.*)");
            }
            $files[$rel] = ['data' => (string) file_get_contents($abs), 'x' => is_executable($abs)];
        }
    };
    $walk('');
    ksort($files, SORT_STRING);
    return $files;
}

function write_tree(string $dir, array $files): void
{
    mkdir($dir, 0755, true);
    foreach ($files as $path => $f) {
        $abs = "$dir/$path";
        if (!is_dir(dirname($abs))) {
            mkdir(dirname($abs), 0755, true);
        }
        file_put_contents($abs, $f['data']);
        chmod($abs, $f['x'] ? 0755 : 0644);
    }
}

// drop removes a directory of the workshop's own; links are removed, never followed.
function drop(string $path): void
{
    if (is_link($path) || is_file($path)) {
        unlink($path);
        return;
    }
    if (!is_dir($path)) {
        return;
    }
    foreach (scandir($path) as $n) {
        if ($n !== '.' && $n !== '..') {
            drop("$path/$n");
        }
    }
    rmdir($path);
}

// stage makes a fresh private directory under KOMBINAT_DATA, gone when the run ends.
function stage(): string
{
    $dir = data_dir() . '/stage/' . bin2hex(random_bytes(8));
    mkdir($dir, 0700, true);
    register_shutdown_function(static function () use ($dir): void {
        drop($dir);
    });
    return $dir;
}

// to_trash moves a directory away instead of deleting it.
function to_trash(string $dir): string
{
    $trash = data_dir() . '/trash';
    if (!is_dir($trash)) {
        mkdir($trash, 0700, true);
    }
    $to = $trash . '/' . basename($dir) . '-' . gmdate('Ymd-His') . '-' . bin2hex(random_bytes(3));
    move($dir, $to);
    return $to;
}

function move(string $from, string $to): void
{
    if (!@rename($from, $to)) {
        fail('internal', 'cannot move ' . basename($from) . ': the modules directory must be writable and share one filesystem with KOMBINAT_DATA');
    }
}

function read_json(string $file): array
{
    if (!is_file($file)) {
        return [];
    }
    $v = json_decode((string) file_get_contents($file), true, 64);
    if (!is_array($v)) {
        fail('internal', basename($file) . ' is damaged');
    }
    return $v;
}

function write_json(string $file, array $v): void
{
    $tmp = $file . '.' . bin2hex(random_bytes(4));
    file_put_contents($tmp, json_encode($v, JSON_FLAGS | JSON_PRETTY_PRINT) . "\n");
    rename($tmp, $file);
}

// locked runs $fn while no other run uses the workshop's state.
function locked(callable $fn): array
{
    $h = fopen(data_dir() . '/lock', 'c');
    $end = microtime(true) + 10;
    while (!flock($h, LOCK_EX | LOCK_NB)) {
        if (microtime(true) > $end) {
            fail('conflict', 'another workshop run is busy; try again');
        }
        usleep(50000);
    }
    try {
        return $fn();
    } finally {
        flock($h, LOCK_UN);
        fclose($h);
    }
}

// emit appends one event line to KOMBINAT_EVENTS (unset when run standalone: no events).
function emit(string $op, string $name, string $summary, array $payload): void
{
    $file = getenv('KOMBINAT_EVENTS');
    if (!is_string($file) || $file === '') {
        return;
    }
    $e = ['action' => "workshop.$op", 'subject' => "plugin/$name", 'summary' => $summary, 'payload' => ['plugin' => $name] + $payload];
    file_put_contents($file, json_encode($e, JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE) . "\n", FILE_APPEND | LOCK_EX);
}

// ---- actors ------------------------------------------------------------------

// actor is who the core says asked for this run (KOMBINAT_ACTOR, DECISIONS.md 34); a run by
// hand, without the core, has none.
function actor(): string
{
    $a = getenv('KOMBINAT_ACTOR');
    return is_string($a) ? $a : '';
}

// need_actor refuses unless the run is by hand or the core's actor is one of $allowed.
function need_actor(array $allowed, string $what): void
{
    $a = actor();
    if ($a !== '' && !in_array($a, $allowed, true)) {
        fail('forbidden', "only " . implode(', ', $allowed) . " may $what; this run is by " . printable($a));
    }
}
