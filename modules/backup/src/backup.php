<?php
// Backup: copies of a Kombinat installation. src/cli.php, src/api.php and
// src/worker.php all call this file. A copy is a directory of its own in
// target.dir; it gets its final name only after every file in it was read back
// and compared, so an unfinished one never looks like a good one.
declare(strict_types=1);

namespace Kombinat\Backup;

use PDO;

const OPS = ['status', 'now', 'check', 'config'];
const JSON_FLAGS = JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR;
const EXIT_CODES = ['internal' => 1, 'invalid' => 2, 'not_found' => 3, 'conflict' => 4, 'config' => 5, 'forbidden' => 7,
    'target' => 10, 'space' => 11, 'database' => 12, 'unreadable' => 13, 'damaged' => 14];
const FORMAT = 'kombinat-backup';
const NAME_RE = '/^kombinat-backup-(\d{8}T\d{6}Z)$/';
const LEFTOVER_RE = '/^\.kombinat-backup-\d{8}T\d{6}Z\.(partial|removing)$/';
// The files that belong to a copy itself; everything else is under files/.
const MARKER = 'backup.json';
const MANIFEST = 'manifest.json';
const SUMS = 'SHA256SUMS';
// Always left out, whatever the settings say: logins, tokens and keys.
const SECRET_PATHS = ['interfaces-web/logins', 'interfaces-web/sessions', 'coop/identity.json'];
const SECRET_NAMES = '/token|secret|passw|credential|api[_-]?key|private[_-]?key|^identity\.json$|^\.env|^\.?netrc$|^\.npmrc$|^id_(rsa|dsa|ecdsa|ed25519)|\.(pem|key|p12|pfx|kdbx)$/i';
// Files that mean nothing once their program is gone.
const PASSING_NAMES = '/^\.tmp-|^\.events-|\.lock$|^lock$|\.alive$|^alive$|-(wal|shm|journal)$/';
const WAIT_SECONDS = 20; // how long `now` waits for the worker, inside the core's 30 s for one run

// The defaults mirror config.default.toml; tests/backup.sh checks that they match.
const DEFAULTS = [
    'enabled' => false,
    'target' => ['dir' => ''],
    'keep' => ['copies' => 14],
    'daily' => ['enabled' => true, 'hour' => 12, 'retry_minutes' => 60],
    'limits' => ['file_mb' => 64, 'total_mb' => 2048],
    'exclude' => ['paths' => ['workshop/repo.git', 'workshop/trash']],
    'gates' => ['human_actors' => ['cli', 'web', 'tui']],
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

// strict turns every PHP warning into an exception, so nothing but the answer
// reaches stdout, and keeps everything this module writes to its owner.
function strict(): void
{
    umask(0077);
    error_reporting(E_ALL);
    ini_set('display_errors', 'stderr');
    set_error_handler(static function (int $no, string $msg, string $file, int $line): bool {
        if (!(error_reporting() & $no)) {
            return false;
        }
        throw new \ErrorException($msg, 0, $no, $file, $line);
    });
}

function respond(array $req): array
{
    $op = $req['op'] ?? null;
    try {
        if (!is_string($op) || !in_array($op, OPS, true)) {
            fail('invalid', 'op must be one of ' . implode(', ', OPS));
        }
        $cfg = config();
        $data = match ($op) {
            'status' => status($cfg),
            'now' => now($cfg),
            'check' => check($cfg, $req['name'] ?? null),
            'config' => $cfg,
        };
        return [['ok' => true, 'op' => $op, 'data' => $data], 0];
    } catch (Failure $e) {
        $code = $e->kind;
    } catch (\Throwable $e) {
        $code = 'internal';
    }
    return [['ok' => false, 'op' => is_string($op) ? $op : null, 'error' => ['code' => $code, 'message' => $e->getMessage()]], EXIT_CODES[$code]];
}

// ---- config ------------------------------------------------------------------

function config(): array
{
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
        foreach (DEFAULTS as $table => $keys) {
            if (is_array($keys)) {
                $given = $in[$table] ?? [];
                is_array($given) || fail('config', "$table must be a table");
                $cfg[$table] = array_replace($keys, array_intersect_key($given, $keys)); // lists are replaced, not merged
            } elseif (array_key_exists($table, $in)) {
                $cfg[$table] = $in[$table];
            }
        }
    }
    foreach ([['keep', 'copies', 1, 365], ['daily', 'hour', 0, 23], ['daily', 'retry_minutes', 5, 1440], ['limits', 'file_mb', 1, 4096], ['limits', 'total_mb', 1, 1048576]] as [$t, $k, $min, $max]) {
        $v = $cfg[$t][$k];
        (is_int($v) && $v >= $min && $v <= $max) || fail('config', "$t.$k must be an integer from $min to $max");
    }
    is_bool($cfg['daily']['enabled']) || fail('config', 'daily.enabled must be true or false');
    $dir = $cfg['target']['dir'];
    (is_string($dir) && ($dir === '' || (str_starts_with($dir, '/') && !preg_match('#(^|/)\.\.?(/|$)|[\x00-\x1f]#', $dir)))) || fail('config', 'target.dir must be an absolute path without . or ..');
    foreach (['exclude' => 'paths', 'gates' => 'human_actors'] as $t => $k) {
        $v = $cfg[$t][$k];
        (is_array($v) && array_is_list($v) && array_filter($v, static fn ($x) => !is_string($x) || trim($x, '/') === '') === []) || fail('config', "$t.$k must be a list of names");
    }
    return $cfg;
}

// zone makes local times local: PHP does not read the system's time zone itself.
function zone(): \DateTimeZone
{
    $names = [(string) getenv('TZ')];
    if (is_readable('/etc/timezone')) {
        $names[] = trim((string) file_get_contents('/etc/timezone'));
    }
    if (is_link('/etc/localtime')) {
        $names[] = preg_replace('#^.*/zoneinfo/#', '', (string) readlink('/etc/localtime'));
    }
    foreach ($names as $n) {
        if ($n !== '' && in_array($n, \DateTimeZone::listIdentifiers(\DateTimeZone::ALL_WITH_BC), true)) {
            return new \DateTimeZone($n);
        }
    }
    return new \DateTimeZone('UTC');
}

function data_dir(): string
{
    $dir = getenv('KOMBINAT_DATA');
    if (!is_string($dir) || $dir === '' || !is_dir($dir)) {
        fail('config', 'KOMBINAT_DATA must name the data directory of this module: run through kombinat');
    }
    return (string) realpath($dir);
}

// root is the installation this module runs in: KOMBINAT_DATA is ROOT/var/modules/backup.
function root(): string
{
    $data = data_dir();
    if (basename(dirname($data)) !== 'modules' || basename(dirname($data, 2)) !== 'var') {
        fail('config', 'KOMBINAT_DATA must be ROOT/var/modules/NAME: the installation to copy is found from it');
    }
    return dirname($data, 3);
}

// install names this installation in its copies, so two that share a target
// directory never delete each other's.
function install(): string
{
    return substr(hash('sha256', php_uname('n') . "\n" . root()), 0, 16);
}

function own_target(): string
{
    return data_dir() . '/copies';
}

// target answers the directory of the copies and makes it when only the last
// part is missing. A drive that is not there must not become a folder here.
function target(array $cfg, bool $make): string
{
    $dir = $cfg['target']['dir'] === '' ? own_target() : rtrim($cfg['target']['dir'], '/');
    if ($dir === '') {
        fail('target', 'target.dir cannot be the root of the file system');
    }
    if (preg_match('#^/mnt/[a-z](?=/|$)#', $dir, $m) && (!is_dir($m[0]) || stat($m[0])['dev'] === stat('/mnt')['dev'])) {
        fail('target', "the drive {$m[0]} is not there");
    }
    if (!is_dir($dir)) {
        if (!is_dir(dirname($dir))) {
            fail('target', 'the folder above target.dir is not there');
        }
        if (!$make) {
            return $dir;
        }
        try {
            mkdir($dir, 0700);
        } catch (\ErrorException) {
            is_dir($dir) || fail('target', 'target.dir cannot be made');
        }
    }
    $real = (string) realpath($dir);
    if ($cfg['target']['dir'] !== '' && str_starts_with($real . '/', root() . '/')) {
        fail('target', 'target.dir is inside the installation it should protect; leave it empty or name a folder elsewhere');
    }
    return $real;
}

// ---- files of this module ------------------------------------------------------

function read_json(string $path): ?array
{
    if (!is_file($path)) {
        return null;
    }
    try {
        $v = json_decode((string) file_get_contents($path), true, 64);
    } catch (\ErrorException) {
        return null;
    }
    return is_array($v) ? $v : null;
}

function write_file(string $path, string $text): void
{
    $tmp = $path . '.new';
    $f = fopen($tmp, 'w');
    if (fwrite($f, $text) !== strlen($text) || !fflush($f)) {
        fail('internal', 'a file could not be written');
    }
    fsync($f);
    fclose($f);
    rename($tmp, $path);
}

function write_json(string $path, array $v): void
{
    write_file($path, json_encode($v, JSON_FLAGS | JSON_PRETTY_PRINT | JSON_INVALID_UTF8_SUBSTITUTE) . "\n");
}

function remember(array $change): void
{
    $path = data_dir() . '/state.json';
    write_json($path, array_replace(read_json($path) ?? [], $change));
}

// hold takes a lock file or answers null when somebody else has it. A look by
// held() is over in no time, so it is not taken for an owner.
function hold(string $name): mixed
{
    $f = fopen(data_dir() . '/' . $name, 'c+');
    for ($i = 0; $i < 10; $i++) {
        if (flock($f, LOCK_EX | LOCK_NB)) {
            return $f;
        }
        usleep(50000);
    }
    fclose($f);
    return null;
}

function held(string $name): bool
{
    $f = fopen(data_dir() . '/' . $name, 'c+');
    $free = flock($f, LOCK_SH | LOCK_NB);
    fclose($f);
    return !$free;
}

function stamp(?int $at = null): string
{
    return gmdate('Y-m-d\TH:i:s\Z', $at ?? time());
}

// ---- what goes into a copy -------------------------------------------------------

// is_database goes by the first bytes, and by the name when there is something
// else in it: a destroyed database must fail the copy, not pass as a plain file.
function is_database(string $path): bool
{
    if (preg_match('/\.(db|sqlite3?)$/i', $path) && filesize($path) > 0) {
        return true;
    }
    $f = fopen($path, 'r');
    $head = fread($f, 16);
    fclose($f);
    return $head === "SQLite format 3\0";
}

// collect answers [files, skipped]: files are [path from the root, is a
// database, size]; skipped is [path, why] for what a person may miss.
function collect(array $cfg, string $root): array
{
    $files = [];
    $skipped = [];
    $exclude = array_map(static fn ($p) => trim($p, '/'), $cfg['exclude']['paths']);
    $max = $cfg['limits']['file_mb'] << 20;
    $under = static function (string $path, array $list): bool {
        foreach ($list as $p) {
            if ($path === $p || str_starts_with($path, $p . '/')) {
                return true;
            }
        }
        return false;
    };
    $file = static function (string $rel) use ($root, $max, &$files, &$skipped): void {
        $path = "$root/$rel";
        if (is_link($path)) {
            $skipped[] = [$rel, 'link'];
        } elseif (preg_match(SECRET_NAMES, basename($rel))) {
            $skipped[] = [$rel, 'secret'];
        } elseif (!is_file($path)) {
            file_exists($path) && $skipped[] = [$rel, 'special'];
        } elseif (!preg_match(PASSING_NAMES, basename($rel))) {
            try {
                $size = filesize($path);
                $db = is_database($path);
            } catch (\ErrorException) {
                if (file_exists($path)) {
                    fail('unreadable', 'a file of ' . owner($rel) . ' cannot be read');
                }
                return; // gone in the meantime
            }
            if (!$db && $size > $max) {
                $skipped[] = [$rel, 'large'];
            } else {
                $files[] = [$rel, $db, $size];
            }
        }
    };
    foreach (glob("$root/config/*.local.toml") ?: [] as $p) {
        $file('config/' . basename($p));
    }
    foreach (names("$root/var") as $n) {
        if (is_file("$root/var/$n") && !is_link("$root/var/$n") && !preg_match(PASSING_NAMES, $n) && is_database("$root/var/$n")) {
            $file("var/$n");
        }
    }
    $walk = static function (string $rel) use (&$walk, $file, $root, $exclude, $under, &$skipped): void {
        foreach (names("$root/var/modules" . ($rel === '' ? '' : "/$rel")) as $n) {
            $at = $rel === '' ? $n : "$rel/$n";
            $path = "$root/var/modules/$at";
            if ($at === basename(data_dir())) {
                continue; // its own copies and state
            }
            if ($under($at, SECRET_PATHS)) {
                $skipped[] = ["var/modules/$at", 'secret'];
            } elseif ($under($at, $exclude)) {
                $skipped[] = ["var/modules/$at", 'excluded'];
            } elseif (is_dir($path) && !is_link($path)) {
                if (preg_match('/^(secrets?|tokens|credentials)$/i', $n)) {
                    $skipped[] = ["var/modules/$at", 'secret'];
                } else {
                    $walk($at);
                }
            } else {
                $file("var/modules/$at");
            }
        }
    };
    is_dir("$root/var/modules") && $walk('');
    return [$files, $skipped];
}

function names(string $dir): array
{
    try {
        $all = scandir($dir);
    } catch (\ErrorException) {
        if (is_dir($dir)) {
            fail('unreadable', 'a folder under var cannot be read');
        }
        return [];
    }
    return array_values(array_diff($all, ['.', '..']));
}

// owner names a file for a message without its own name, which may be private.
function owner(string $rel): string
{
    return preg_match('#^var/modules/([a-z0-9-]+)/#', $rel, $m) ? "module {$m[1]}" : (str_starts_with($rel, 'config/') ? 'the settings' : 'the core');
}

// ---- making a copy -----------------------------------------------------------------

// run makes one copy, records how it went and answers it.
function run(array $cfg, string $why): array
{
    $lock = hold('run.lock') ?? fail('conflict', 'a copy is being made right now');
    $started = microtime(true);
    remember(['running' => stamp()]);
    try {
        $made = make($cfg, $why);
        $made['took_ms'] = (int) round((microtime(true) - $started) * 1000);
        $failed = null;
    } catch (\Throwable $e) {
        // Only messages written here are shown: a system error may quote a private file name.
        $failed = $e instanceof Failure ? $e : new Failure('internal', 'the copy stopped with an unexpected error (' . basename($e->getFile()) . ':' . $e->getLine() . ')');
    } finally {
        clear_stage();
    }
    if ($failed === null) {
        remember(['running' => null, 'last' => $made, 'failed' => null]);
        emit('backup.made', $made['name'], "Backup made: {$made['files']} files", array_diff_key($made, ['name' => 1, 'dir' => 1]) + ['why' => $why]);
        fclose($lock);
        return $made;
    }
    $before = read_json(data_dir() . '/state.json')['failed'] ?? null;
    remember(['running' => null, 'failed' => ['at' => stamp(), 'since' => $before['since'] ?? stamp(), 'code' => $failed->kind, 'message' => $failed->getMessage()]]);
    emit('backup.failed', 'backup', 'Backup failed: ' . $failed->getMessage(), ['code' => $failed->kind, 'why' => $why]);
    fclose($lock);
    throw $failed;
}

function stage(): string
{
    return data_dir() . '/stage.sqlite';
}

function clear_stage(): void
{
    foreach (['', '-wal', '-shm', '-journal'] as $end) {
        is_file(stage() . $end) && unlink(stage() . $end);
    }
}

function make(array $cfg, string $why): array
{
    $root = root();
    $target = target($cfg, true);
    clear_stage();
    sweep($target);
    [$files, $skipped] = collect($cfg, $root);
    $files !== [] || fail('unreadable', 'nothing to copy was found');
    $sizes = array_column($files, 2);
    $need = array_sum($sizes);
    if ($need > $cfg['limits']['total_mb'] << 20) {
        fail('space', 'the copy would be larger than limits.total_mb');
    }
    $margin = 32 << 20;
    if (disk_free_space($target) < $need + $margin || disk_free_space(data_dir()) < max($sizes) + $margin) {
        fail('space', 'not enough free space for a copy');
    }
    $at = time();
    while (file_exists("$target/" . FORMAT . '-' . gmdate('Ymd\THis\Z', $at)) && $at < time() + 5) {
        usleep(200000);
        $at = max($at, time());
    }
    $name = FORMAT . '-' . gmdate('Ymd\THis\Z', $at);
    $part = "$target/.$name.partial";
    try {
        mkdir($part, 0700);
        write_json("$part/" . MARKER, ['format' => FORMAT, 'version' => 1, 'install' => install()]);
    } catch (\ErrorException) {
        fail('target', 'target.dir cannot be written to');
    }
    $list = [];
    foreach ($files as [$rel, $db]) {
        $from = "$root/$rel";
        if ($db) {
            snapshot($from, $rel);
            $from = stage();
        }
        $done = copy_file($from, "$part/files/$rel", $rel);
        if ($done !== null) {
            $list[] = ['path' => $rel, 'size' => $done[1], 'sha256' => $done[0], 'mode' => sprintf('%04o', fileperms("$root/$rel") & 07777)] + ($db ? ['database' => true] : []);
        }
    }
    // Read back what the target holds; the databases were checked before they were copied.
    foreach ($list as $f) {
        if (!hash_equals($f['sha256'], sum("$part/files/{$f['path']}"))) {
            fail('damaged', 'the copy does not read back as it was written');
        }
    }
    $sums = '';
    foreach ($list as $f) {
        $p = "files/{$f['path']}";
        $esc = strtr($p, ['\\' => '\\\\', "\n" => '\\n']);
        $sums .= ($esc === $p ? '' : '\\') . "{$f['sha256']}  $esc\n";
    }
    $bytes = array_sum(array_column($list, 'size'));
    write_file("$part/" . SUMS, $sums);
    write_json("$part/" . MANIFEST, ['format' => FORMAT, 'version' => 1, 'install' => install(), 'created_at' => stamp($at), 'why' => $why, 'bytes' => $bytes,
        'files' => $list, 'skipped' => array_map(static fn ($s) => ['path' => $s[0], 'why' => $s[1]], $skipped)]);
    retry(static fn () => rename($part, "$target/$name"));
    return ['name' => $name, 'at' => stamp($at), 'dir' => $target, 'files' => count($list), 'bytes' => $bytes, 'databases' => count(array_filter($list, static fn ($f) => isset($f['database']))),
        'skipped' => array_count_values(array_column($skipped, 1)), 'removed' => prune($cfg, $target, $name)];
}

// retry repeats a step a Windows program (a virus scanner, an indexer) may hold up for a moment.
function retry(callable $do): void
{
    for ($i = 0; ; $i++) {
        try {
            $do();
            return;
        } catch (\ErrorException) {
            $i < 10 || fail('target', 'target.dir does not let the finished copy take its name');
            usleep(300000);
        }
    }
}

// snapshot writes one consistent state of an open database into the stage file:
// SQLite reads it inside one transaction, so no half-done change is in it.
function snapshot(string $from, string $rel): void
{
    clear_stage();
    try {
        $db = new PDO('sqlite:' . $from, null, null, [PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION, PDO::SQLITE_ATTR_OPEN_FLAGS => PDO::SQLITE_OPEN_READONLY]);
        $db->exec('PRAGMA busy_timeout = 15000');
        $db->exec('VACUUM INTO ' . $db->quote(stage()));
        $db = null;
    } catch (\PDOException) {
        fail('database', 'a database of ' . owner($rel) . ' cannot be copied: it is damaged, locked, or no SQLite database');
    }
    sound(stage()) || fail('database', 'a database of ' . owner($rel) . ' is damaged');
}

function sound(string $path): bool
{
    try {
        $db = new PDO('sqlite:' . $path, null, null, [PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION, PDO::SQLITE_ATTR_OPEN_FLAGS => PDO::SQLITE_OPEN_READONLY]);
        $rows = $db->query('PRAGMA integrity_check')->fetchAll(PDO::FETCH_COLUMN);
    } catch (\PDOException) {
        return false;
    }
    return $rows === ['ok'];
}

// copy_file answers [sha256, size], or null when the file is gone in the
// meantime. A file that changes while it is read is read again.
function copy_file(string $from, string $to, string $rel): ?array
{
    $put = static function (string $mode) use ($to, $rel): mixed {
        try {
            is_dir(dirname($to)) || mkdir(dirname($to), 0700, true);
            return fopen($to, $mode);
        } catch (\ErrorException) {
            fail('target', 'a file of ' . owner($rel) . ' cannot be written to target.dir, or its name differs from another only in upper and lower case');
        }
    };
    for ($i = 1; ; $i++) {
        try {
            $in = fopen($from, 'r');
        } catch (\ErrorException) {
            clearstatcache();
            return file_exists($from) ? fail('unreadable', 'a file of ' . owner($rel) . ' cannot be read') : null;
        }
        $before = fstat($in);
        // A target without upper and lower case must not put one file over another.
        $out = $put($i === 1 ? 'x' : 'w');
        $hash = hash_init('sha256');
        $size = 0;
        while (!feof($in)) {
            $part = (string) fread($in, 1 << 20);
            hash_update($hash, $part);
            $size += strlen($part);
            if (fwrite($out, $part) !== strlen($part)) {
                fail('space', 'the copy could not be written to the end');
            }
        }
        fflush($out);
        fsync($out);
        fclose($out);
        $after = fstat($in);
        fclose($in);
        if ($i === 3 || ($before['mtime'] === $after['mtime'] && $before['size'] === $after['size'] && $size === $after['size'])) {
            return [hash_final($hash), $size];
        }
    }
}

function sum(string $path): string
{
    try {
        return (string) hash_file('sha256', $path);
    } catch (\ErrorException) {
        return '';
    }
}

// ---- copies that are there --------------------------------------------------------

// ours reports that a directory is a copy, or a leftover, of this installation.
function ours(string $dir): bool
{
    if (is_link($dir) || !is_dir($dir) || is_link("$dir/" . MARKER)) {
        return false;
    }
    $m = read_json("$dir/" . MARKER);
    return ($m['format'] ?? null) === FORMAT && ($m['install'] ?? null) === install();
}

function manifest(string $dir): ?array
{
    $m = read_json("$dir/" . MANIFEST);
    if (($m['format'] ?? null) !== FORMAT || !is_array($m['files'] ?? null) || !is_string($m['created_at'] ?? null)) {
        return null;
    }
    foreach ($m['files'] as $f) {
        if (!is_array($f) || !is_string($f['path'] ?? null) || !is_string($f['sha256'] ?? null) || !is_int($f['size'] ?? null) || preg_match('#^/|(^|/)\.\.(/|$)#', $f['path'])) {
            return null;
        }
    }
    return $m;
}

// copies answers the finished copies of this installation, newest first.
function copies(string $target): array
{
    $out = [];
    foreach (is_dir($target) ? array_reverse(names($target)) : [] as $n) {
        if (preg_match(NAME_RE, $n) && ours("$target/$n") && ($m = manifest("$target/$n")) !== null) {
            $out[] = ['name' => $n, 'at' => $m['created_at'], 'files' => count($m['files']), 'bytes' => $m['bytes'] ?? 0, 'why' => $m['why'] ?? '',
                'skipped' => array_count_values(array_column($m['skipped'] ?? [], 'why'))];
        }
    }
    return $out;
}

// remove deletes a copy this module made and nothing else. The copy loses its
// name first, so a half-deleted one never looks good, and its marker last, so
// the next run finds it and goes on.
function remove(string $dir): void
{
    foreach (names($dir) as $n) {
        if ($n !== MARKER) {
            erase("$dir/$n");
        }
    }
    is_file("$dir/" . MARKER) && unlink("$dir/" . MARKER);
    rmdir($dir);
}

function erase(string $path): void
{
    if (is_link($path) || !is_dir($path)) {
        unlink($path);
        return;
    }
    foreach (names($path) as $n) {
        erase("$path/$n");
    }
    rmdir($path);
}

// foreign reports a file in a copy that this module did not put there.
function foreign(string $dir, array $manifest): bool
{
    $known = array_fill_keys([MARKER, MANIFEST, SUMS], true);
    foreach ($manifest['files'] as $f) {
        $known["files/{$f['path']}"] = true;
    }
    $look = static function (string $rel) use (&$look, $dir, $known): bool {
        foreach (names("$dir/$rel") as $n) {
            $at = $rel === '' ? $n : "$rel/$n";
            if (is_dir("$dir/$at") && !is_link("$dir/$at") ? $look($at) : !isset($known[$at])) {
                return true;
            }
        }
        return false;
    };
    return $look('');
}

// prune keeps the newest keep.copies; $new is never deleted. A copy somebody
// put a file into is left alone.
function prune(array $cfg, string $target, string $new): int
{
    $n = 0;
    foreach (array_slice(copies($target), $cfg['keep']['copies']) as $c) {
        $dir = "$target/{$c['name']}";
        if ($c['name'] === $new || foreign($dir, manifest($dir))) {
            continue;
        }
        try {
            rename($dir, "$target/.{$c['name']}.removing");
            remove("$target/.{$c['name']}.removing");
            $n++;
        } catch (\ErrorException) {
            // Held by another program: the next run tries again. The new copy is good either way.
        }
    }
    return $n;
}

// sweep deletes what an interrupted run of this installation left behind.
function sweep(string $target): void
{
    foreach (names($target) as $n) {
        $dir = "$target/$n";
        if (!preg_match(LEFTOVER_RE, $n) || is_link($dir) || !is_dir($dir)) {
            continue;
        }
        try {
            if (ours($dir)) {
                remove($dir);
            } elseif (names($dir) === []) {
                rmdir($dir);
            }
        } catch (\ErrorException) {
            // Held by another program: it keeps its hidden name, so nobody takes it for a copy.
        }
    }
}

// check reads a whole copy again: every sum, and every database.
function check(array $cfg, mixed $name): array
{
    $target = target($cfg, false);
    $name ??= copies($target)[0]['name'] ?? fail('not_found', 'there is no copy yet');
    if (!is_string($name) || !preg_match(NAME_RE, $name)) {
        fail('invalid', 'name must be the name of a copy, as status lists it');
    }
    $dir = "$target/$name";
    ours($dir) || fail('not_found', 'there is no copy of this installation with that name');
    $m = manifest($dir) ?? fail('damaged', 'the list of files of this copy cannot be read');
    $bad = [];
    $lock = hold('run.lock') ?? fail('conflict', 'a copy is being made right now');
    try {
        foreach ($m['files'] as $f) {
            $path = "$dir/files/{$f['path']}";
            $good = hash_equals($f['sha256'], sum($path));
            if ($good && ($f['database'] ?? false)) {
                clear_stage(); // SQLite never opens the copy itself: that could leave files next to it
                copy($path, stage());
                $good = sound(stage());
            }
            $good || $bad[] = $f['path'];
        }
    } finally {
        clear_stage();
        fclose($lock);
    }
    return ['name' => $name, 'good' => $bad === [], 'files' => count($m['files']), 'bad' => $bad];
}

// ---- when ------------------------------------------------------------------------------

// planned is the last moment at which a copy was to be made: daily.hour today,
// or yesterday when today's is still to come.
function planned(array $cfg, int $now): int
{
    $t = (new \DateTimeImmutable('@' . $now))->setTimezone(zone())->setTime($cfg['daily']['hour'], 0);
    return $t->getTimestamp() <= $now ? $t->getTimestamp() : $t->modify('-1 day')->getTimestamp();
}

// due reports that the daily copy is missing: also one the computer slept through.
function due(array $cfg, int $now): bool
{
    if (!$cfg['daily']['enabled']) {
        return false;
    }
    $state = read_json(data_dir() . '/state.json') ?? [];
    $failed = strtotime($state['failed']['at'] ?? '');
    if ($failed !== false && $now - $failed < $cfg['daily']['retry_minutes'] * 60 && $now >= $failed) {
        return false;
    }
    try {
        $last = copies(target($cfg, false))[0]['at'] ?? '';
    } catch (Failure) {
        $last = $state['last']['at'] ?? ''; // run says what is wrong with the target
    }
    $last = strtotime($last);
    return $last === false || $last < planned($cfg, $now) || $last > $now + 86400;
}

function status(array $cfg): array
{
    $state = read_json(data_dir() . '/state.json') ?? [];
    $problem = null;
    $copies = [];
    $dir = $cfg['target']['dir'] === '' ? own_target() : $cfg['target']['dir'];
    try {
        $dir = target($cfg, false);
        $copies = copies($dir);
    } catch (Failure $e) {
        $problem = ['code' => $e->kind, 'message' => $e->getMessage()];
    }
    $worker = held('worker.lock') ? trim((string) file_get_contents(data_dir() . '/worker.lock')) : null;
    return [
        'last' => $copies[0] ?? null,
        'known' => $problem !== null ? ($state['last'] ?? null) : null, // the last one made, when the target cannot be looked at
        'copies' => $copies,
        'target' => ['dir' => $dir, 'windows' => preg_match('#^/mnt/([a-z])(/.*)?$#', $dir, $m) ? strtoupper($m[1]) . ':' . strtr($m[2] ?? '/', '/', '\\') : null,
            'inside' => $cfg['target']['dir'] === '', 'problem' => $problem],
        'failed' => $state['failed'] ?? null,
        'running' => held('run.lock'),
        'daily' => ['enabled' => $cfg['daily']['enabled'], 'hour' => $cfg['daily']['hour'], 'worker' => $worker !== null, 'old_settings' => $worker !== null && $worker !== fingerprint($cfg),
            'late' => $cfg['daily']['enabled'] && ($copies[0]['at'] ?? '') !== '' && strtotime($copies[0]['at']) < planned($cfg, time()) - 86400],
        'keep' => $cfg['keep']['copies'],
    ];
}

function fingerprint(array $cfg): string
{
    return hash('sha256', json_encode($cfg, JSON_FLAGS));
}

// now makes a copy at once. The core ends a run after 30 seconds, the worker's
// has no limit, so the worker does it when it runs with the same settings.
function now(array $cfg): array
{
    $actor = getenv('KOMBINAT_ACTOR');
    if (is_string($actor) && $actor !== '' && !in_array($actor, $cfg['gates']['human_actors'], true)) {
        fail('forbidden', 'only the human starts a copy: each new one pushes out the oldest');
    }
    $data = data_dir();
    if (!held('worker.lock') || trim((string) file_get_contents("$data/worker.lock")) !== fingerprint($cfg)) {
        return ['done' => true, 'copy' => run($cfg, 'asked')];
    }
    if (held('run.lock')) {
        fail('conflict', 'a copy is being made right now');
    }
    $id = bin2hex(random_bytes(8));
    write_file("$data/request", $id);
    $end = microtime(true) + WAIT_SECONDS;
    while (microtime(true) < $end) {
        usleep(200000);
        $answer = read_json("$data/answer.json");
        if (($answer['id'] ?? null) === $id) {
            isset($answer['error']) && fail($answer['error']['code'], $answer['error']['message']);
            return ['done' => true, 'copy' => $answer['copy']];
        }
    }
    return ['done' => false, 'copy' => null];
}

// answer does what `now` asked the worker for.
function answer(array $cfg): void
{
    $path = data_dir() . '/request';
    if (!is_file($path)) {
        return;
    }
    $old = time() - filemtime($path) > 300; // asked before the computer stopped: the daily copy covers it
    $id = trim((string) file_get_contents($path));
    unlink($path);
    if ($old) {
        return;
    }
    try {
        $res = ['id' => $id, 'copy' => run($cfg, 'asked')];
    } catch (Failure $e) {
        $res = ['id' => $id, 'error' => ['code' => $e->kind, 'message' => $e->getMessage()]];
    }
    write_json(data_dir() . '/answer.json', $res);
}

// ---- events --------------------------------------------------------------------------------

// emit records one event: in the file of a single run, or over the bus from the
// worker. An event that cannot be written never spoils a copy.
function emit(string $action, string $subject, string $summary, array $payload): void
{
    $line = json_encode(['action' => $action, 'subject' => $subject, 'summary' => $summary, 'payload' => (object) $payload], JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE);
    try {
        $file = getenv('KOMBINAT_EVENTS');
        $bus = getenv('KOMBINAT_BUS');
        if (is_string($file) && $file !== '') {
            file_put_contents($file, $line . "\n", FILE_APPEND);
        } elseif (is_string($bus) && $bus !== '') {
            $s = stream_socket_client('unix://' . $bus, $no, $err, 5);
            stream_set_timeout($s, 10);
            fwrite($s, "POST /events HTTP/1.1\r\nHost: bus\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " . strlen($line) . "\r\n\r\n" . $line);
            $head = (string) fgets($s);
            fclose($s);
            preg_match('#^HTTP/1\.[01] 2#', $head) || fwrite(STDERR, stamp() . " the event $action was refused\n");
        }
    } catch (\Throwable) {
        fwrite(STDERR, stamp() . " the event $action could not be written\n");
    }
}
