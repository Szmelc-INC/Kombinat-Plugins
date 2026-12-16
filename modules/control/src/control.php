<?php
// Control: the one handler behind both entrypoints. src/cli.php turns argv into a request and
// src/api.php reads one as JSON from stdin; both call respond().
// Everything it acts on comes from closed lists: the units in units.names, and the processes of
// those units or of programs under the root. Programs run by argv, never through a shell.
// State in KOMBINAT_DATA: update.json and update.log (the last update), update.sh and build/ (a running one).
declare(strict_types=1);

namespace Kombinat\Control;

const JSON_FLAGS = JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR | JSON_INVALID_UTF8_SUBSTITUTE;
// Exit code per failure kind, shared by the CLI and the api entrypoint.
const EXIT_CODES = ['internal' => 1, 'invalid' => 2, 'not_found' => 3, 'conflict' => 4, 'config' => 5, 'system' => 6];
const UNIT_RE = '/^[A-Za-z0-9][A-Za-z0-9_.@-]{0,99}\.(service|timer|socket)$/D';
const UPDATE_UNIT = 'kombinat-update.service';

// The defaults mirror config.default.toml; tests/control.sh checks that they match.
const DEFAULTS = [
    'enabled' => false,
    'root' => ['dir' => ''],
    'units' => ['names' => ['kombinat.service', 'kombinat-web.service']],
    'update' => ['remote' => 'origin', 'branch' => 'main'],
    'allow' => ['units' => true, 'kill' => true, 'update' => true, 'cache' => true],
    'tools' => ['systemctl' => 'systemctl', 'systemd_run' => 'systemd-run', 'journalctl' => 'journalctl', 'git' => 'git', 'find_session' => true],
    'limits' => ['budget_seconds' => 25, 'log_lines' => 500, 'processes' => 200],
];

// The operations with the fields each one takes; provides.api names them as control.<op>.
const OPS = [
    'overview' => [],
    'unit' => ['action', 'unit'],
    'processes' => [],
    'kill' => ['pid', 'start', 'signal'],
    'logs' => ['unit', 'lines'],
    'doctor' => [],
    'update_check' => [],
    'update' => ['rebuild'],
    'update_status' => [],
    'cache_clear' => [],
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
        config();
        data_dir();
        $fn = __NAMESPACE__ . '\\op_' . $op;
        return [['ok' => true, 'op' => $op, 'data' => $fn($req)], 0];
    } catch (Failure $e) {
        $code = $e->kind;
    } catch (\Throwable $e) {
        $code = 'internal';
    }
    $doc = ['ok' => false, 'op' => is_string($op) ? $op : null, 'error' => ['code' => $code, 'message' => $e->getMessage()]];
    return [$doc, EXIT_CODES[$code]];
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
    foreach (['root', 'units', 'update', 'allow', 'tools', 'limits'] as $t) {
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
    $str('root', 'dir', '#^(|/[^\x00-\x1f]+)$#D', 'empty or an absolute path');
    $str('update', 'remote', '#^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$#D', 'the name of a git remote');
    $str('update', 'branch', '#^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$#D', 'a branch name');
    foreach (['systemctl', 'systemd_run', 'journalctl', 'git'] as $k) {
        $str('tools', $k, '#^[A-Za-z0-9_./][A-Za-z0-9_./-]*$#D', 'a program name or path');
    }
    $units = $cfg['units']['names'] ?? null;
    if (!is_array($units) || !array_is_list($units) || !$units || count($units) > 50) {
        fail('config', 'units.names must be a list of 1 to 50 unit names');
    }
    foreach ($units as $u) {
        if (!is_string($u) || !preg_match(UNIT_RE, $u)) {
            fail('config', 'units.names holds something that is not a unit name');
        }
    }
    foreach ([['allow', 'units'], ['allow', 'kill'], ['allow', 'update'], ['allow', 'cache'], ['tools', 'find_session']] as [$t, $k]) {
        if (!is_bool($cfg[$t][$k] ?? null)) {
            fail('config', "$t.$k must be true or false");
        }
    }
    foreach (['budget_seconds' => [5, 600], 'log_lines' => [10, 5000], 'processes' => [10, 2000]] as $k => [$min, $max]) {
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

function root_dir(): string
{
    $dir = realpath(config()['root']['dir'] ?: dirname(__DIR__, 3));
    if ($dir === false || !is_dir("$dir/modules")) {
        fail('config', 'root.dir is not a Kombinat root');
    }
    return $dir;
}

function need_allowed(string $what): void
{
    if (!config()['allow'][$what]) {
        fail('conflict', "allow.$what is off in the config");
    }
}

// ---- processes of this run ---------------------------------------------------

// run executes argv without a shell inside the time left of this run's budget.
// It answers [exit code, stdout, stderr].
function run(array $argv, array $env = []): array
{
    static $deadline = null;
    $deadline ??= microtime(true) + config()['limits']['budget_seconds'];
    $base = ['LANG' => 'C.UTF-8', 'LC_ALL' => 'C.UTF-8', 'NO_COLOR' => '1', 'SYSTEMD_COLORS' => '0', 'SYSTEMD_PAGER' => '', 'GIT_TERMINAL_PROMPT' => '0'];
    foreach (['PATH', 'HOME', 'TMPDIR'] as $k) {
        $v = getenv($k);
        if (is_string($v)) {
            $base[$k] = $v;
        }
    }
    $pipes = [];
    try {
        $p = proc_open($argv, [['file', '/dev/null', 'r'], ['pipe', 'w'], ['pipe', 'w']], $pipes, data_dir(), $env + $base);
    } catch (\ErrorException) {
        $p = false;
    }
    if (!is_resource($p)) {
        fail('config', 'cannot run ' . basename($argv[0]) . ': is it installed?');
    }
    $out = [1 => '', 2 => ''];
    $open = $pipes;
    foreach ($open as $pipe) {
        stream_set_blocking($pipe, false);
    }
    while ($open) {
        $left = $deadline - microtime(true);
        if ($left <= 0 || strlen($out[1]) + strlen($out[2]) > 8 << 20) {
            proc_terminate($p, 9);
            proc_close($p);
            fail('system', basename($argv[0]) . ' did not finish within limits.budget_seconds');
        }
        $r = array_values($open);
        $w = $e = null;
        stream_select($r, $w, $e, 0, (int) min(200000, $left * 1e6 + 1));
        foreach ($open as $i => $pipe) {
            $chunk = (string) fread($pipe, 1 << 16);
            $out[$i] .= $chunk;
            if ($chunk === '' && feof($pipe)) {
                fclose($pipe);
                unset($open[$i]);
            }
        }
    }
    return [proc_close($p), $out[1], $out[2]];
}

// session_env reaches the user's systemd: the core passes no session variables (issue 20).
function session_env(): array
{
    if (!config()['tools']['find_session'] || !function_exists('posix_getuid')) {
        return [];
    }
    $dir = '/run/user/' . posix_getuid();
    return is_dir($dir) ? ['XDG_RUNTIME_DIR' => $dir, 'DBUS_SESSION_BUS_ADDRESS' => "unix:path=$dir/bus"] : [];
}

function systemctl(array $args): string
{
    [$code, $out, $err] = run([config()['tools']['systemctl'], '--user', ...$args], session_env());
    if ($code !== 0) {
        fail('system', "systemctl $args[0]: " . (mask(trim($err)) ?: "exit $code"));
    }
    return $out;
}

// detach runs argv as a unit of its own: it outlives this run and a restart of the core.
function detach(string $unit, array $argv, array $opts = []): void
{
    $cmd = [config()['tools']['systemd_run'], '--user', '--quiet', '--collect', "--unit=$unit", ...$opts, '--', ...$argv];
    [$code, , $err] = run($cmd, session_env());
    if ($code !== 0) {
        fail('system', 'systemd-run: ' . (mask(trim($err)) ?: "exit $code"));
    }
}

function git(array $args, bool $check = true): string
{
    [$code, $out, $err] = run([config()['tools']['git'], '-C', root_dir(), ...$args]);
    if ($code !== 0 && $check) {
        fail('system', "git $args[0]: " . substr(mask(trim($err)) ?: "exit $code", 0, 500));
    }
    return $code === 0 ? trim($out) : '';
}

// mask hides what looks like a credential and keeps foreign text printable.
function mask(string $s): string
{
    if (preg_match('//u', $s) !== 1) {
        $s = (string) preg_replace('/[^\x09\x0a\x20-\x7e]/', '?', $s);
    }
    $s = (string) preg_replace('/[^\P{Cc}\n\t]|\p{Cf}/u', '?', $s);
    $s = (string) preg_replace('#(://[^/\s:@]+:)[^@\s]+@#', '$1***@', $s);
    $s = (string) preg_replace('/\b(gh[pousr]_|github_pat_|sk-|xox[abprs]-)[A-Za-z0-9_-]{10,}/', '$1***', $s);
    $s = (string) preg_replace('/\b(Bearer|Basic)\s+[A-Za-z0-9._~+\/=-]{8,}/i', '$1 ***', $s);
    $s = (string) preg_replace('/((?:token|password|passwd|secret|api[_-]?key|login)["\']?\s*[=: ]\s*["\']?)[^\s"\',;]{6,}/i', '$1***', $s);
    return (string) preg_replace('/\b[0-9a-f]{64,}\b/i', '***', $s);
}

// emit appends one event line to KOMBINAT_EVENTS (unset when run standalone: no events).
function emit(string $op, string $subject, string $summary, array $payload): void
{
    $file = getenv('KOMBINAT_EVENTS');
    if (!is_string($file) || $file === '') {
        return;
    }
    $e = ['action' => "control.$op", 'subject' => $subject, 'summary' => $summary, 'payload' => $payload];
    file_put_contents($file, json_encode($e, JSON_FLAGS) . "\n", FILE_APPEND | LOCK_EX);
}

// ---- services ----------------------------------------------------------------

function units(): array
{
    $props = 'Id,Description,LoadState,ActiveState,SubState,MainPID,MemoryCurrent,ActiveEnterTimestamp,NRestarts,UnitFileState';
    $out = systemctl(['show', ...config()['units']['names'], '--timestamp=unix', "--property=$props"]);
    $rows = [];
    foreach (preg_split('/\n\n+/', trim($out)) as $block) {
        $p = [];
        foreach (explode("\n", $block) as $line) {
            [$k, $v] = explode('=', $line, 2) + [1 => ''];
            $p[$k] = $v;
        }
        if (!isset($p['Id'])) {
            continue;
        }
        $num = static fn (string $k): int => ctype_digit($p[$k] ?? '') && strlen($p[$k]) < 18 ? (int) $p[$k] : 0;
        $since = ltrim($p['ActiveEnterTimestamp'] ?? '', '@');
        $active = ($p['ActiveState'] ?? '') === 'active';
        $rows[] = [
            'name' => $p['Id'], 'description' => mask($p['Description'] ?? ''), 'found' => ($p['LoadState'] ?? '') === 'loaded',
            'active' => $p['ActiveState'] ?? '', 'sub' => $p['SubState'] ?? '', 'enabled' => ($p['UnitFileState'] ?? '') === 'enabled',
            'pid' => $num('MainPID'), 'memory' => $num('MemoryCurrent'), 'restarts' => $num('NRestarts'),
            'since' => $active && ctype_digit($since) && $since !== '0' ? gmdate('Y-m-d\TH:i:s\Z', (int) $since) : '',
        ];
    }
    return $rows;
}

function op_overview(array $req): array
{
    return ['root' => root_dir(), 'units' => units(), 'allow' => config()['allow'], 'log_lines' => config()['limits']['log_lines']];
}

function need_unit(mixed $v): string
{
    if (!is_string($v) || !in_array($v, config()['units']['names'], true)) {
        fail('not_found', 'unit must be one of units.names: ' . implode(', ', config()['units']['names']));
    }
    return $v;
}

// op_unit starts, stops or restarts one unit, or all of them without a unit. The call is handed
// to systemd with a short delay, so the answer gets out before the core itself goes down.
function op_unit(array $req): array
{
    need_allowed('units');
    $action = $req['action'] ?? null;
    if (!in_array($action, ['start', 'stop', 'restart'], true)) {
        fail('invalid', 'action must be start, stop or restart');
    }
    $units = isset($req['unit']) ? [need_unit($req['unit'])] : config()['units']['names'];
    detach('kombinat-control-' . bin2hex(random_bytes(4)), [config()['tools']['systemctl'], '--user', $action, ...$units], ['--on-active=1s', '--timer-property=AccuracySec=100ms']);
    emit('unit', implode(',', $units), "$action " . implode(', ', $units), ['action' => $action, 'units' => $units]);
    return ['action' => $action, 'units' => $units, 'delay_seconds' => 1];
}

// ---- processes -----------------------------------------------------------------

function proc_file(int $pid, string $name): string
{
    try {
        return (string) file_get_contents("/proc/$pid/$name");
    } catch (\ErrorException) {
        return ''; // gone, or not ours
    }
}

// proc_list reads every process of this user that belongs to a listed unit or runs a program
// under the root, with its start time, which tells a process from a later one with the same pid.
function proc_list(): array
{
    $root = root_dir();
    $hz = 100; // USER_HZ, fixed by the Linux ABI
    $up = (float) file_get_contents('/proc/uptime');
    $uid = function_exists('posix_getuid') ? posix_getuid() : getmyuid();
    $rows = [];
    foreach (scandir('/proc') as $n) {
        if (!ctype_digit($n)) {
            continue;
        }
        $pid = (int) $n;
        $stat = proc_file($pid, 'stat');
        $end = strrpos($stat, ')');
        if ($end === false || !preg_match('/^Uid:\s+(\d+)/m', proc_file($pid, 'status'), $m) || (int) $m[1] !== $uid) {
            continue;
        }
        $f = explode(' ', substr($stat, $end + 2)); // $f[0] is field 3, the state
        // The innermost unit of the control group path.
        preg_match_all('#/([^/\n]+\.(?:service|scope))(?=[/\n]|$)#', proc_file($pid, 'cgroup'), $m);
        $unit = end($m[1]) ?: '';
        try {
            $exe = (string) readlink("/proc/$pid/exe");
        } catch (\ErrorException) {
            $exe = '';
        }
        $listed = in_array($unit, [...config()['units']['names'], UPDATE_UNIT], true);
        if (!$listed && !str_starts_with($exe, "$root/")) {
            continue;
        }
        $cmd = trim(str_replace("\0", ' ', proc_file($pid, 'cmdline'))) ?: '[' . substr($stat, strpos($stat, '(') + 1, $end - strpos($stat, '(') - 1) . ']';
        $rows[$pid] = [
            'pid' => $pid, 'ppid' => (int) $f[1], 'state' => $f[0], 'start' => (int) $f[19], 'unit' => $listed ? $unit : '',
            'seconds' => (int) max(0, $up - (int) $f[19] / $hz), 'cpu_seconds' => round(((int) $f[11] + (int) $f[12]) / $hz, 1),
            'memory' => (int) $f[21] * 4096, 'command' => substr(mask(substr($cmd, 0, 2000)), 0, 200),
        ];
    }
    // This run and the processes above it would only show the question being asked.
    $own = [];
    for ($p = getmypid(); isset($rows[$p]) && count($own) < 20; $p = $rows[$p]['ppid']) {
        if (str_contains($rows[$p]['command'], 'control/src/')) {
            $own[] = $p;
        }
    }
    foreach ($own as $p) {
        unset($rows[$p]);
    }
    ksort($rows);
    return array_slice($rows, 0, config()['limits']['processes'], true);
}

function op_processes(array $req): array
{
    return ['processes' => array_values(proc_list())];
}

function op_kill(array $req): array
{
    need_allowed('kill');
    $pid = $req['pid'] ?? null;
    $signal = $req['signal'] ?? 'TERM';
    if (!is_int($pid) || $pid < 2 || !in_array($signal, ['TERM', 'INT', 'HUP', 'KILL'], true) || (isset($req['start']) && !is_int($req['start']))) {
        fail('invalid', 'kill takes pid, optional start (integers) and signal TERM, INT, HUP or KILL');
    }
    $p = proc_list()[$pid] ?? null;
    if ($p === null) {
        fail('not_found', "no process $pid of Kombinat");
    }
    if (isset($req['start']) && $req['start'] !== $p['start']) {
        fail('conflict', "pid $pid is another process by now; list the processes again");
    }
    [$code, , $err] = run(['kill', '-s', $signal, (string) $pid]);
    if ($code !== 0) {
        fail('system', 'kill: ' . (mask(trim($err)) ?: "exit $code"));
    }
    emit('kill', "process/$pid", "sent SIG$signal to $pid", ['pid' => $pid, 'signal' => $signal, 'unit' => $p['unit'], 'command' => $p['command']]);
    return ['pid' => $pid, 'signal' => $signal, 'command' => $p['command']];
}

// ---- debug -----------------------------------------------------------------------

function op_logs(array $req): array
{
    $unit = ($req['unit'] ?? null) === UPDATE_UNIT ? UPDATE_UNIT : need_unit($req['unit'] ?? null);
    $lines = $req['lines'] ?? 100;
    $max = config()['limits']['log_lines'];
    if (!is_int($lines) || $lines < 1 || $lines > $max) {
        fail('invalid', "lines must be an integer from 1 to $max");
    }
    [$code, $out, $err] = run([config()['tools']['journalctl'], '--user', '--no-pager', '--quiet', '-o', 'short-iso', '-n', (string) $lines, '-u', $unit], session_env());
    if ($code !== 0) {
        fail('system', 'journalctl: ' . (mask(trim($err)) ?: "exit $code"));
    }
    return ['unit' => $unit, 'text' => mask($out)];
}

// op_doctor answers one row per check; ok is null when a check only informs.
function op_doctor(array $req): array
{
    $root = root_dir();
    $rows = [];
    $row = static function (string $name, ?bool $ok, string $text) use (&$rows): void {
        $rows[] = ['name' => $name, 'ok' => $ok, 'text' => substr(mask(trim($text)), 0, 600)];
    };
    $try = static function (string $name, callable $fn) use ($row): void {
        try {
            [$ok, $text] = $fn();
            $row($name, $ok, $text);
        } catch (Failure $e) {
            $row($name, false, $e->getMessage());
        }
    };
    $try('units', static function (): array {
        $bad = array_filter(units(), static fn (array $u): bool => $u['active'] !== 'active');
        return [!$bad, $bad ? implode(', ', array_map(static fn (array $u): string => "{$u['name']} is {$u['active']}", $bad)) : 'all active'];
    });
    $bin = "$root/bin/kombinat";
    $try('core', static fn (): array => is_executable($bin) ? (static fn (array $r): array => [$r[0] === 0, $r[1] ?: $r[2]])(run([$bin, 'version'], ['KOMBINAT_ROOT' => $root])) : [false, "no $bin: run make build"]);
    $try('modules', static fn (): array => is_executable($bin) ? (static fn (array $r): array => [$r[0] === 0, $r[0] === 0 ? $r[1] . $r[2] : $r[2]])(run([$bin, 'module', 'check'], ['KOMBINAT_ROOT' => $root])) : [false, 'no core binary']);
    $try('api', static function () use ($root): array {
        try {
            $rt = json_decode((string) file_get_contents("$root/var/run/api.json"), true);
        } catch (\ErrorException) {
            return [false, 'var/run/api.json is missing: the core does not serve'];
        }
        $port = $rt['port'] ?? 0;
        try {
            $s = stream_socket_client("tcp://127.0.0.1:$port", $no, $why, 2);
        } catch (\ErrorException $e) {
            return [false, "127.0.0.1:$port does not answer"];
        }
        fclose($s);
        return [true, "127.0.0.1:$port, pid " . ($rt['pid'] ?? '?')];
    });
    $try('git', static function (): array {
        $dirty = git(['status', '--porcelain', '--untracked-files=no']);
        return [$dirty === '', git(['rev-parse', '--abbrev-ref', 'HEAD']) . ' ' . git(['log', '-1', '--format=%h %s']) . ($dirty === '' ? '' : "\nchanged files:\n$dirty")];
    });
    $try('secrets', static function () use ($root): array {
        $bad = [];
        foreach (is_dir("$root/secrets") ? scandir("$root/secrets") : [] as $n) {
            if (is_file("$root/secrets/$n") && (fileperms("$root/secrets/$n") & 0077) !== 0) {
                $bad[] = $n;
            }
        }
        return [!$bad, $bad ? 'readable by others: ' . implode(', ', $bad) : 'private'];
    });
    $try('disk', static function () use ($root): array {
        $free = disk_free_space($root);
        $db = is_file("$root/var/kombinat.db") ? filesize("$root/var/kombinat.db") : 0;
        return [$free > 1 << 30, sprintf('%.1f GiB free, database %.1f MiB', $free / (1 << 30), $db / (1 << 20))];
    });
    foreach (['php' => [PHP_BINARY, '-v'], 'go' => ['go', 'version'], 'git program' => [config()['tools']['git'], '--version'], 'systemd' => [config()['tools']['systemctl'], '--version']] as $name => $argv) {
        $try($name, static fn (): array => (static fn (array $r): array => [$r[0] === 0, strtok($r[1] ?: $r[2], "\n") ?: ''])(run($argv, session_env())));
    }
    return ['ok' => !array_filter($rows, static fn (array $r): bool => $r['ok'] === false), 'checks' => $rows];
}

// ---- update ------------------------------------------------------------------------

function read_state(): array
{
    $file = data_dir() . '/update.json';
    $v = is_file($file) ? json_decode((string) file_get_contents($file), true, 16) : null;
    $v = is_array($v) ? $v : [];
    $s = static fn (string $k): string => is_string($v[$k] ?? null) ? mask($v[$k]) : '';
    return ['state' => $s('state') ?: 'none', 'step' => $s('step'), 'from' => $s('from'), 'to' => $s('to'), 'at' => $s('at')];
}

function update_running(): bool
{
    $state = trim(run([config()['tools']['systemctl'], '--user', 'is-active', UPDATE_UNIT], session_env())[1]);
    return in_array($state, ['active', 'activating', 'deactivating', 'reloading'], true);
}

// op_update_check fetches and compares; it changes no file of the checkout.
function op_update_check(array $req): array
{
    ['remote' => $remote, 'branch' => $branch] = config()['update'];
    git(['fetch', '--quiet', '--no-tags', $remote, "+refs/heads/$branch:refs/remotes/$remote/$branch"]);
    $up = "refs/remotes/$remote/$branch";
    [$ahead, $behind] = array_map('intval', preg_split('/\s+/', git(['rev-list', '--left-right', '--count', "HEAD...$up"])));
    $commits = [];
    foreach (array_filter(explode("\n", git(['log', '-n', '50', '--no-merges', '--format=%h%x09%cI%x09%s', "HEAD..$up"]))) as $l) {
        [$id, $at, $subject] = explode("\t", $l, 3) + [1 => '', 2 => ''];
        $commits[] = ['id' => $id, 'at' => $at, 'subject' => mask($subject)];
    }
    $on = git(['rev-parse', '--abbrev-ref', 'HEAD']);
    $dirty = array_values(array_filter(explode("\n", git(['status', '--porcelain', '--untracked-files=no']))));
    $why = [];
    if ($on !== $branch) {
        $why[] = "the checkout is on $on, not on $branch";
    }
    if ($ahead > 0) {
        $why[] = "the checkout has $ahead own commits";
    }
    if ($dirty) {
        $why[] = 'the checkout has changed files: ' . mask(implode(', ', array_map(static fn (string $l): string => trim(substr($l, 2)), array_slice($dirty, 0, 10))));
    }
    return ['head' => git(['rev-parse', '--short', 'HEAD']), 'target' => git(['rev-parse', '--short', $up]), 'branch' => $on, 'ahead' => $ahead, 'behind' => $behind, 'commits' => $commits, 'blocked' => $why, 'update' => read_state()];
}

// op_update starts the update as a unit of its own and answers at once (src/update.sh).
function op_update(array $req): array
{
    need_allowed('update');
    $rebuild = $req['rebuild'] ?? false;
    if (!is_bool($rebuild)) {
        fail('invalid', 'rebuild must be true or false');
    }
    if (update_running()) {
        fail('conflict', 'an update is running');
    }
    $c = op_update_check([]);
    if ($c['blocked']) {
        fail('conflict', implode('; ', $c['blocked']));
    }
    if ($c['behind'] === 0 && !$rebuild) {
        fail('conflict', 'nothing to update; use rebuild to build the current version again');
    }
    $data = data_dir();
    // A copy runs: the update replaces this module's files.
    copy(__DIR__ . '/update.sh', "$data/update.sh");
    file_put_contents("$data/update.log", '');
    file_put_contents("$data/update.json", json_encode(['state' => 'running', 'step' => 'start', 'from' => $c['head'], 'to' => $c['target'], 'at' => gmdate('Y-m-d\TH:i:s\Z')], JSON_FLAGS) . "\n");
    $t = config()['tools'];
    $path = getenv('PATH');
    detach(UPDATE_UNIT, ['bash', "$data/update.sh", root_dir(), $data, config()['update']['remote'], config()['update']['branch'], $t['git'], $t['systemctl'], ...config()['units']['names']],
        ['--setenv=PATH=' . (is_string($path) && $path !== '' ? $path : '/usr/local/bin:/usr/bin'), '--property=RuntimeMaxSec=1800']);
    emit('update', 'checkout', ($rebuild && $c['behind'] === 0 ? 'rebuild of ' : "update from {$c['head']} to ") . $c['target'], ['from' => $c['head'], 'to' => $c['target'], 'commits' => $c['behind']]);
    return ['from' => $c['head'], 'to' => $c['target']];
}

function op_update_status(array $req): array
{
    $state = read_state();
    $running = update_running();
    // A killed update cannot write its own end.
    if ($state['state'] === 'running' && !$running && read_state()['state'] === 'running') {
        $state['state'] = 'failed';
    }
    $file = data_dir() . '/update.log';
    $log = is_file($file) ? (string) file_get_contents($file, false, null, max(0, filesize($file) - 65536)) : '';
    return $state + ['log' => mask($log)];
}

// ---- maintenance ---------------------------------------------------------------------

// op_cache_clear removes the built module entrypoints; the next run of each builds it again.
function op_cache_clear(array $req): array
{
    need_allowed('cache');
    $dir = root_dir() . '/var/cache/modules';
    $n = 0;
    $bytes = 0;
    if (is_dir($dir) && !is_link($dir)) {
        foreach (scandir($dir) as $f) {
            if (is_file("$dir/$f") && !is_link("$dir/$f")) {
                $bytes += filesize("$dir/$f");
                unlink("$dir/$f");
                $n++;
            }
        }
    }
    emit('cache', 'var/cache/modules', "removed $n built entrypoints", ['files' => $n, 'bytes' => $bytes]);
    return ['files' => $n, 'bytes' => $bytes];
}
