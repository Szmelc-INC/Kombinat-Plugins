<?php
// Approvals: the one handler behind both entrypoints. src/cli.php turns argv into
// a request and src/api.php reads one as JSON from stdin; both call respond().
// State lives in KOMBINAT_DATA/approvals.sqlite. Every change commits first, then
// appends one event line to KOMBINAT_EVENTS (unset when run standalone: no events).
declare(strict_types=1);

namespace Kombinat\Approvals;

use PDO;

const TIERS = ['read', 'write', 'exec'];
// pending -> approved | rejected | withdrawn; approved -> claimed | withdrawn. "expired" is an
// approved request nobody claimed in time: it is computed on read, never stored.
const STATES = ['pending', 'approved', 'rejected', 'withdrawn', 'claimed', 'expired'];
// The operations; provides.api names them as approvals.<op>.
const OPS = ['request', 'list', 'show', 'approve', 'reject', 'withdraw', 'claim'];
// The author of a stamp no human gave (gate.tiers).
const POLICY = 'policy';
const DB_FILE = 'approvals.sqlite';
const SCHEMA_VERSION = 1;
// A requester or stamp author: an unverified label, lowercase like an actor name.
const NAME_RE = '/^[a-z0-9][a-z0-9.-]{0,63}$/D';
const SUBJECT_RE = '#^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$#D';
const DIGEST_RE = '/^[0-9a-f]{64}$/D';
// The core reads event lines of at most 64 KiB and summaries of at most 1000 bytes.
const EVENT_LINE_MAX = 60000;
const SUMMARY_MAX = 900;
const JSON_FLAGS = JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR;
// Exit code per failure kind, shared by the CLI and the api entrypoint.
const EXIT_CODES = ['internal' => 1, 'invalid' => 2, 'not_found' => 3, 'conflict' => 4, 'config' => 5];

// The defaults mirror config.default.toml; tests/approvals.sh checks that they match.
const DEFAULTS = [
    'enabled' => false,
    'gate' => ['tiers' => ['write', 'exec']],
    'request' => ['default_requester' => 'operator', 'title_max_bytes' => 200, 'detail_max_bytes' => 16384, 'max_pending' => 50],
    'stamp' => ['default_by' => 'operator', 'reason_max_bytes' => 2000, 'reject_needs_reason' => true, 'valid_minutes' => 1440],
    'list' => ['default_limit' => 200, 'max_limit' => 1000],
    'storage' => ['busy_timeout_ms' => 5000],
];

// What was asked never changes after it was asked, and stamps are append-only: the triggers hold
// even against a bug in this file.
const SCHEMA_1 = <<<'SQL'
CREATE TABLE requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tier TEXT NOT NULL CHECK (tier IN ('read', 'write', 'exec')),
  title TEXT NOT NULL,
  detail TEXT NOT NULL,
  subject TEXT NOT NULL,
  requester TEXT NOT NULL,
  digest TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('pending', 'approved', 'rejected', 'withdrawn', 'claimed')),
  valid_until TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX requests_state ON requests(state);
CREATE INDEX requests_subject ON requests(subject);
CREATE TABLE stamps (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  request_id INTEGER NOT NULL REFERENCES requests(id),
  verdict TEXT NOT NULL CHECK (verdict IN ('approve', 'reject', 'withdraw', 'claim')),
  by TEXT NOT NULL,
  reason TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX stamps_request ON stamps(request_id);
CREATE TRIGGER requests_frozen BEFORE UPDATE OF id, tier, title, detail, subject, requester, digest, created_at ON requests
BEGIN SELECT RAISE(ABORT, 'a request is frozen'); END;
CREATE TRIGGER requests_kept BEFORE DELETE ON requests BEGIN SELECT RAISE(ABORT, 'requests are kept'); END;
CREATE TRIGGER stamps_frozen BEFORE UPDATE ON stamps BEGIN SELECT RAISE(ABORT, 'stamps are append-only'); END;
CREATE TRIGGER stamps_kept BEFORE DELETE ON stamps BEGIN SELECT RAISE(ABORT, 'stamps are append-only'); END;
SQL;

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

// strict turns every PHP warning into an exception, so nothing but the
// answer reaches stdout.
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
        if (!is_string($op) || !in_array($op, OPS, true)) {
            fail('invalid', 'op must be one of ' . implode(', ', OPS));
        }
        unset($req['op']);
        $cfg = config();
        $db = open($cfg);
        [$data, $event] = match ($op) {
            'request' => write($db, fn () => op_request($db, $cfg, $req)),
            'list' => [op_list($db, $cfg, $req), null],
            'show' => [op_show($db, $req), null],
            'approve', 'reject' => write($db, fn () => op_stamp($db, $cfg, $op, $req)),
            'withdraw' => write($db, fn () => op_withdraw($db, $cfg, $req)),
            'claim' => write($db, fn () => op_claim($db, $cfg, $req)),
        };
        if ($event !== null) {
            emit($event);
        }
        return [['ok' => true, 'op' => $op, 'data' => $data], 0];
    } catch (Failure $e) {
        $code = $e->kind;
    } catch (\Throwable $e) {
        $code = 'internal';
    }
    $doc = ['ok' => false, 'op' => is_string($op) ? $op : null, 'error' => ['code' => $code, 'message' => $e->getMessage()]];
    return [$doc, EXIT_CODES[$code]];
}

// ---- config ----------------------------------------------------------------

// config merges KOMBINAT_CONFIG (the core's merged module config) over the
// defaults and validates every key the code reads.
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
        // Tables merge, arrays and scalars replace, as in the core.
        foreach ($in as $k => $v) {
            $cfg[$k] = is_array($v) && is_array($cfg[$k] ?? null) ? array_replace($cfg[$k], $v) : $v;
        }
    }
    foreach (['gate', 'request', 'stamp', 'list', 'storage'] as $table) {
        if (!is_array($cfg[$table] ?? null)) {
            fail('config', "$table must be a table");
        }
    }
    $tiers = $cfg['gate']['tiers'] ?? null;
    if (!is_array($tiers) || !array_is_list($tiers) || array_filter($tiers, static fn ($t) => !in_array($t, TIERS, true))) {
        fail('config', 'gate.tiers must be an array of ' . implode(', ', TIERS));
    }
    $int = static function (string $table, string $key, int $min, int $max) use ($cfg): void {
        $v = $cfg[$table][$key] ?? null;
        if (!is_int($v) || $v < $min || $v > $max) {
            fail('config', "$table.$key must be an integer from $min to $max");
        }
    };
    $int('request', 'title_max_bytes', 1, 1000);
    $int('request', 'detail_max_bytes', 1, 60000);
    $int('request', 'max_pending', 1, 10000);
    $int('stamp', 'reason_max_bytes', 1, 8192);
    $int('stamp', 'valid_minutes', 0, 525600);
    $int('list', 'max_limit', 1, 10000);
    $int('list', 'default_limit', 1, $cfg['list']['max_limit']);
    $int('storage', 'busy_timeout_ms', 0, 60000);
    if (!is_bool($cfg['stamp']['reject_needs_reason'] ?? null)) {
        fail('config', 'stamp.reject_needs_reason must be true or false');
    }
    foreach ([['request', 'default_requester'], ['stamp', 'default_by']] as [$table, $key]) {
        $v = $cfg[$table][$key] ?? null;
        if (!is_string($v) || !preg_match(NAME_RE, $v) || $v === POLICY) {
            fail('config', "$table.$key must be a lowercase name (letters, digits, dot, hyphen) other than " . POLICY);
        }
    }
    return $cfg;
}

// ---- storage ---------------------------------------------------------------

function open(array $cfg): PDO
{
    $dir = getenv('KOMBINAT_DATA');
    if (!is_string($dir) || $dir === '') {
        fail('config', 'KOMBINAT_DATA is not set: run through kombinat, or point it at a private directory to run standalone');
    }
    if (!is_dir($dir)) {
        fail('config', 'KOMBINAT_DATA is not a directory: ' . $dir);
    }
    // One run at a time creates the database: switching a new file to WAL does not wait for a busy database.
    $lock = fopen($dir . '/open.lock', 'c');
    if ($lock === false || !flock($lock, LOCK_EX)) {
        fail('config', 'KOMBINAT_DATA is not writable: ' . $dir);
    }
    $db = new PDO('sqlite:' . $dir . '/' . DB_FILE, null, null, [
        PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION,
        PDO::ATTR_DEFAULT_FETCH_MODE => PDO::FETCH_ASSOC,
    ]);
    $db->exec('PRAGMA busy_timeout = ' . $cfg['storage']['busy_timeout_ms']);
    $db->exec('PRAGMA foreign_keys = ON');
    $db->exec('PRAGMA journal_mode = WAL');
    migrate($db);
    fclose($lock);
    return $db;
}

// migrate moves the schema forward only; a newer schema than the code is refused.
function migrate(PDO $db): void
{
    $version = static fn (): int => (int) $db->query('PRAGMA user_version')->fetchColumn();
    if ($version() === SCHEMA_VERSION) {
        return;
    }
    write($db, static function () use ($db, $version): array {
        $v = $version();
        if ($v > SCHEMA_VERSION) {
            fail('config', "the database schema is version $v, newer than this module's " . SCHEMA_VERSION);
        }
        if ($v < 1) {
            $db->exec(SCHEMA_1);
        }
        $db->exec('PRAGMA user_version = ' . SCHEMA_VERSION);
        return [null, null];
    });
}

// write runs fn in one immediate transaction: all of it commits, or none.
function write(PDO $db, callable $fn): array
{
    $db->exec('BEGIN IMMEDIATE');
    try {
        $result = $fn();
        $db->exec('COMMIT');
        return $result;
    } catch (\Throwable $e) {
        try {
            $db->exec('ROLLBACK');
        } catch (\Throwable) {
            // The transaction is gone already; the first error is the one to report.
        }
        throw $e;
    }
}

function now(int $plusSeconds = 0): string
{
    return gmdate('Y-m-d\TH:i:s\Z', time() + $plusSeconds);
}

function all(PDO $db, string $sql, array $params = []): array
{
    $st = $db->prepare($sql);
    $st->execute($params);
    return $st->fetchAll();
}

function find(PDO $db, int $id): array
{
    return request_out(all($db, 'SELECT * FROM requests WHERE id = ?', [$id])[0] ?? fail('not_found', "no request #$id"));
}

// digest names exactly what a human saw when stamping; a claim must repeat it.
function digest(string $tier, string $subject, string $title, string $detail): string
{
    return hash('sha256', json_encode([$tier, $subject, $title, $detail], JSON_FLAGS));
}

function request_out(array $r): array
{
    $expired = $r['state'] === 'approved' && $r['valid_until'] !== null && $r['valid_until'] <= now();
    return [
        'id' => (int) $r['id'],
        'tier' => $r['tier'],
        'title' => $r['title'],
        'detail' => $r['detail'],
        'subject' => $r['subject'],
        'requester' => $r['requester'],
        'digest' => $r['digest'],
        'state' => $expired ? 'expired' : $r['state'],
        'valid_until' => $r['valid_until'],
        'created_at' => $r['created_at'],
        'updated_at' => $r['updated_at'],
    ];
}

function stamps(PDO $db, int $id): array
{
    return array_map(static fn (array $s): array => [
        'id' => (int) $s['id'], 'verdict' => $s['verdict'], 'by' => $s['by'], 'reason' => $s['reason'], 'created_at' => $s['created_at'],
    ], all($db, 'SELECT * FROM stamps WHERE request_id = ? ORDER BY id', [$id]));
}

// ---- validation ------------------------------------------------------------

function only(array $req, array $allowed): void
{
    $unknown = array_diff(array_keys($req), $allowed);
    if ($unknown) {
        fail('invalid', 'unknown fields: ' . implode(', ', $unknown) . ' (allowed: ' . implode(', ', $allowed) . ')');
    }
}

function id_field(array $req): int
{
    $v = $req['id'] ?? fail('invalid', 'id is required');
    if (!is_int($v) || $v < 1) {
        fail('invalid', 'id must be a positive integer');
    }
    return $v;
}

// text_field keeps the text byte for byte apart from blanks around it. Invisible and bidirectional
// characters are refused: the human must see exactly what they stamp.
function text_field(mixed $v, string $name, int $max, bool $multiline): string
{
    if (!is_string($v)) {
        fail('invalid', "$name must be text");
    }
    if (!preg_match('//u', $v)) {
        fail('invalid', "$name must be valid UTF-8");
    }
    $v = trim($v);
    if ($v === '') {
        fail('invalid', "$name must not be empty");
    }
    if (strlen($v) > $max) {
        fail('invalid', "$name is longer than $max bytes");
    }
    $control = $multiline ? '/[\x00-\x08\x0b-\x1f\x7f]/' : '/[\x00-\x1f\x7f]/';
    $invisible = '/[\x{80}-\x{9f}\x{ad}\x{61c}\x{180e}\x{200b}-\x{200f}\x{2028}-\x{202e}\x{2060}-\x{206f}\x{feff}\x{e0000}-\x{e007f}]/u';
    if (preg_match($control, $v) || preg_match($invisible, $v)) {
        fail('invalid', "$name holds control or invisible characters");
    }
    return $v;
}

function choice(mixed $v, string $name, array $choices): string
{
    if (!is_string($v) || !in_array($v, $choices, true)) {
        fail('invalid', "$name must be one of " . implode(', ', $choices));
    }
    return $v;
}

function name_field(mixed $v, string $name): string
{
    if (!is_string($v) || !preg_match(NAME_RE, $v)) {
        fail('invalid', "$name must be a lowercase name (letters, digits, dot, hyphen)");
    }
    if ($v === POLICY) {
        fail('invalid', "$name must not be " . POLICY . ': that author is reserved');
    }
    return $v;
}

function subject_field(mixed $v): string
{
    if (!is_string($v) || !preg_match(SUBJECT_RE, $v)) {
        fail('invalid', 'subject must be a short reference such as task/12 (letters, digits, . _ : / -)');
    }
    return $v;
}

function reason_field(array $cfg, array $req, bool $required): string
{
    $v = $req['reason'] ?? '';
    if ($v === '' && !$required) {
        return '';
    }
    return text_field($v, 'reason', $cfg['stamp']['reason_max_bytes'], true);
}

// digest_field checks the digest a caller repeats against the stored one.
function digest_field(array $req, array $r, bool $required): void
{
    $v = $req['digest'] ?? null;
    if ($v === null && !$required) {
        return;
    }
    if (!is_string($v) || !preg_match(DIGEST_RE, $v)) {
        fail('invalid', 'digest must be the 64 hex characters that request and show answer');
    }
    if (!hash_equals($r['digest'], $v)) {
        fail('conflict', "the digest does not belong to request #{$r['id']}: this is not what was asked");
    }
}

// ---- operations ------------------------------------------------------------

function add_stamp(PDO $db, int $id, string $verdict, string $by, string $reason): void
{
    $db->prepare('INSERT INTO stamps (request_id, verdict, by, reason, created_at) VALUES (?, ?, ?, ?, ?)')
        ->execute([$id, $verdict, $by, $reason, now()]);
}

function set_state(PDO $db, array $cfg, int $id, string $state): void
{
    $minutes = $cfg['stamp']['valid_minutes'];
    $until = $state === 'approved' && $minutes > 0 ? now($minutes * 60) : null;
    $db->prepare('UPDATE requests SET state = ?, valid_until = COALESCE(?, valid_until), updated_at = ? WHERE id = ?')
        ->execute([$state, $until, now(), $id]);
}

// answer builds the response data and the event of one change.
function answer(PDO $db, string $op, int $id, string $by, string $summary, string $reason): array
{
    $r = find($db, $id);
    $payload = ['request' => $r, 'by' => $by, 'reason' => $reason];
    $lean = $payload;
    unset($lean['request']['detail']);
    $lean['request']['detail_omitted'] = strlen($r['detail']);
    return [
        ['request' => $r, 'stamps' => stamps($db, $id)],
        ['action' => $op, 'subject' => "approval/$id", 'summary' => $summary, 'payload' => $payload, 'lean' => [$lean]],
    ];
}

function op_request(PDO $db, array $cfg, array $req): array
{
    only($req, ['tier', 'title', 'detail', 'subject', 'requester']);
    $tier = choice($req['tier'] ?? fail('invalid', 'tier is required'), 'tier', TIERS);
    $title = text_field($req['title'] ?? fail('invalid', 'title is required'), 'title', $cfg['request']['title_max_bytes'], false);
    $detail = text_field($req['detail'] ?? fail('invalid', 'detail is required: the exact command, prompt or diff to approve'), 'detail', $cfg['request']['detail_max_bytes'], true);
    $subject = isset($req['subject']) && $req['subject'] !== '' ? subject_field($req['subject']) : '';
    $by = name_field($req['requester'] ?? $cfg['request']['default_requester'], 'requester');
    $gated = in_array($tier, $cfg['gate']['tiers'], true);
    $waiting = (int) all($db, "SELECT COUNT(*) AS n FROM requests WHERE requester = ? AND state = 'pending'", [$by])[0]['n'];
    if ($gated && $waiting >= $cfg['request']['max_pending']) {
        fail('conflict', "$by already has $waiting requests waiting (request.max_pending)");
    }
    $now = now();
    $db->prepare('INSERT INTO requests (tier, title, detail, subject, requester, digest, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)')
        ->execute([$tier, $title, $detail, $subject, $by, digest($tier, $subject, $title, $detail), 'pending', $now, $now]);
    $id = (int) $db->lastInsertId();
    if (!$gated) {
        add_stamp($db, $id, 'approve', POLICY, "gate.tiers does not hold $tier");
        set_state($db, $cfg, $id, 'approved');
    }
    return answer($db, 'request', $id, $by, ($gated ? 'Waiting for a stamp' : 'Approved by policy') . ": $title ($tier, $by)", '');
}

function op_list(PDO $db, array $cfg, array $req): array
{
    only($req, ['state', 'tier', 'requester', 'subject', 'limit']);
    $where = [];
    $params = [];
    if (isset($req['state'])) {
        $state = choice($req['state'], 'state', STATES);
        if ($state === 'approved' || $state === 'expired') {
            // Both are stored as approved; the time decides.
            $where[] = "state = 'approved' AND " . ($state === 'expired' ? 'valid_until <= ?' : '(valid_until IS NULL OR valid_until > ?)');
            $params[] = now();
        } else {
            $where[] = 'state = ?';
            $params[] = $state;
        }
    }
    if (isset($req['tier'])) {
        $where[] = 'tier = ?';
        $params[] = choice($req['tier'], 'tier', TIERS);
    }
    if (isset($req['requester'])) {
        $where[] = 'requester = ?';
        $params[] = name_field($req['requester'], 'requester');
    }
    if (isset($req['subject'])) {
        $where[] = 'subject = ?';
        $params[] = subject_field($req['subject']);
    }
    $limit = $req['limit'] ?? $cfg['list']['default_limit'];
    if (!is_int($limit) || $limit < 1 || $limit > $cfg['list']['max_limit']) {
        fail('invalid', "limit must be an integer from 1 to {$cfg['list']['max_limit']}");
    }
    $sql = 'SELECT * FROM requests' . ($where ? ' WHERE ' . implode(' AND ', $where) : '') . " ORDER BY state = 'pending' DESC, id DESC LIMIT $limit";
    $rows = array_map(static function (array $r): array {
        $r = request_out($r);
        unset($r['detail']);
        return $r;
    }, all($db, $sql, $params));
    return ['requests' => $rows, 'pending' => (int) all($db, "SELECT COUNT(*) AS n FROM requests WHERE state = 'pending'")[0]['n']];
}

function op_show(PDO $db, array $req): array
{
    only($req, ['id']);
    $r = find($db, id_field($req));
    return ['request' => $r, 'stamps' => stamps($db, $r['id'])];
}

// op_stamp is the human's yes or no. Only a pending request takes it, so a second stamp is a conflict.
function op_stamp(PDO $db, array $cfg, string $op, array $req): array
{
    only($req, ['id', 'by', 'reason', 'digest']);
    $r = find($db, id_field($req));
    $by = name_field($req['by'] ?? $cfg['stamp']['default_by'], 'by');
    $reason = reason_field($cfg, $req, $op === 'reject' && $cfg['stamp']['reject_needs_reason']);
    digest_field($req, $r, false);
    if ($r['state'] !== 'pending') {
        fail('conflict', "request #{$r['id']} is not waiting for a stamp (state: {$r['state']})");
    }
    if ($op === 'approve' && $by === $r['requester'] && $by !== $cfg['stamp']['default_by']) {
        fail('conflict', "$by asked for request #{$r['id']} and cannot approve it");
    }
    add_stamp($db, $r['id'], $op, $by, $reason);
    set_state($db, $cfg, $r['id'], $op === 'approve' ? 'approved' : 'rejected');
    return answer($db, $op, $r['id'], $by, ($op === 'approve' ? 'Approved' : 'Rejected') . ": {$r['title']} ({$r['tier']}, {$r['requester']})", $reason);
}

// op_withdraw takes a request back: it only ever removes a permission.
function op_withdraw(PDO $db, array $cfg, array $req): array
{
    only($req, ['id', 'by', 'reason']);
    $r = find($db, id_field($req));
    $by = name_field($req['by'] ?? $cfg['request']['default_requester'], 'by');
    $reason = reason_field($cfg, $req, false);
    if (!in_array($r['state'], ['pending', 'approved', 'expired'], true)) {
        fail('conflict', "request #{$r['id']} cannot be withdrawn (state: {$r['state']})");
    }
    add_stamp($db, $r['id'], 'withdraw', $by, $reason);
    set_state($db, $cfg, $r['id'], 'withdrawn');
    return answer($db, 'withdraw', $r['id'], $by, "Withdrawn: {$r['title']} ({$r['tier']}, {$r['requester']})", $reason);
}

// op_claim spends an approval: exactly one caller gets exit 0, and only for what was stamped.
function op_claim(PDO $db, array $cfg, array $req): array
{
    only($req, ['id', 'by', 'tier', 'digest']);
    $r = find($db, id_field($req));
    // The requester names the tier, so whoever does the work says which tier it really needs.
    $tier = choice($req['tier'] ?? fail('invalid', 'tier is required: the tier this work needs'), 'tier', TIERS);
    $by = name_field($req['by'] ?? $cfg['request']['default_requester'], 'by');
    digest_field($req, $r, true);
    if ($tier !== $r['tier']) {
        fail('conflict', "request #{$r['id']} asked for {$r['tier']}, this work needs $tier");
    }
    if ($r['state'] !== 'approved') {
        fail('conflict', "request #{$r['id']} is not approved (state: {$r['state']})");
    }
    add_stamp($db, $r['id'], 'claim', $by, '');
    set_state($db, $cfg, $r['id'], 'claimed');
    return answer($db, 'claim', $r['id'], $by, "Claimed: {$r['title']} ({$r['tier']}, $by)", '');
}

// ---- events ----------------------------------------------------------------

// emit appends one event line after the commit. A payload too large for one
// line falls back to its lean variants, which say what they left out.
function emit(array $ev): void
{
    $path = getenv('KOMBINAT_EVENTS');
    if (!is_string($path) || $path === '') {
        return;
    }
    $line = '';
    foreach ([$ev['payload'], ...$ev['lean'], ['omitted' => true]] as $payload) {
        $line = json_encode([
            'action' => 'approvals.' . $ev['action'],
            'subject' => $ev['subject'],
            'summary' => cut($ev['summary'], SUMMARY_MAX),
            'payload' => (object) $payload,
        ], JSON_FLAGS);
        if (strlen($line) <= EVENT_LINE_MAX) {
            break;
        }
    }
    try {
        $ok = file_put_contents($path, $line . "\n", FILE_APPEND | LOCK_EX) !== false;
        $why = 'write failed';
    } catch (\Throwable $e) {
        $ok = false;
        $why = $e->getMessage();
    }
    if (!$ok) {
        fail('internal', 'the change is saved, but its event was not written: ' . $why);
    }
}

// cut shortens s to at most max bytes without splitting a UTF-8 character.
function cut(string $s, int $max): string
{
    if (strlen($s) <= $max) {
        return $s;
    }
    $s = substr($s, 0, $max - 3);
    while ($s !== '' && !preg_match('//u', $s)) {
        $s = substr($s, 0, -1);
    }
    return $s . '…';
}
