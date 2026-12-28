<?php
// Wiki CLI entrypoint: raw folders in, one indexable Markdown article per folder out.
// Mesh:       kombinat module run wiki -- COMMAND [flags] [args]
// Standalone: KOMBINAT_DATA=/abs/dir php -f modules/wiki/src/cli.php -- COMMAND [flags] [args]
// Exit codes: 0 done, 1 runtime error, 2 usage or validation error, 3 unknown unit, 7 not this actor's to run.
declare(strict_types=1);

namespace Wiki;

require __DIR__ . '/loop.php';

const USAGE = <<<'TXT'
    wiki — turn raw folders into wiki articles that memory5 indexes instead of the raw trees.

    Usage: cli.php COMMAND [flags] [args]
      units [--json]                         the configured units, each new, stale or fresh against its article
      prompt                                 print WIKI.md, the prompt any agent follows
      pack UNIT [--part K] [--reduce] [--data-only]
                                             print the agent's input: the prompt, a task header and raw data;
                                             a unit larger than one part gets NOTES tasks per part, then --reduce
      put UNIT [--part K] [--agent NAME] [FILE|-]
                                             store an agent's answer: notes for part K, else the article
                                             (validated, cleaned, redacted and stamped)
      check [UNIT...] [--json]               validate stored articles
      status [--json]                        units, articles, notes, the articles directory and the scheduled run
      tick [--json]                          one step of the scheduled run: take in the agent's answer, send the
                                             next pack (only with run.on; the core's schedule calls it)
      config                                 print the effective config as JSON
      help                                   this text

    One unit by hand with any agent that reads stdin:
      kombinat module run wiki -- pack UNIT | AGENT | kombinat module run --stdin wiki -- put UNIT --agent AGENT -
    KOMBINAT_DATA holds notes and, unless article.dir is set, the articles.
    TXT;

// The defaults mirror config.default.toml; tests/wiki.sh checks that they match.
const DEFAULTS = [
    'enabled' => false,
    'raw' => [
        'units' => [],
        'exclude' => ['node_modules', 'vendor', 'target', 'build', 'dist', 'out', 'var', 'venv', '__pycache__', 'site-packages', 'coverage'],
        'extensions' => ['md', 'markdown', 'txt', 'rst', 'org', 'adoc', 'go', 'php', 'py', 'js', 'ts', 'tsx', 'jsx', 'rs', 'c', 'h', 'cpp', 'hpp',
            'sh', 'bash', 'lua', 'java', 'kt', 'rb', 'nix', 'toml', 'yaml', 'yml', 'json', 'sql', 'css', 'html', ''],
        'max_depth' => 6,
        'max_files' => 3000,
        'max_file_kb' => 256,
    ],
    'pack' => ['part_bytes' => 7000, 'max_parts' => 8, 'file_bytes' => 2500, 'tree_bytes' => 1500],
    'article' => ['language' => 'en', 'max_bytes' => 12000, 'dir' => ''],
    'redact' => ['patterns' => []],
    'run' => ['on' => false, 'agent' => '', 'allow_sharing' => false, 'every_hours' => 24, 'units' => 4, 'tries' => 3, 'from' => '00:00', 'to' => '00:00'],
    'modules' => ['dispatcher' => 'dispatcher', 'worker' => 'worker', 'fleet' => 'fleet'],
    'gates' => ['human_actors' => ['cli', 'web', 'tui'], 'tick_actors' => ['core:schedule']],
];

const SECTIONS = ['Overview', 'Structure', 'Key facts', 'How to use', 'History and decisions', 'Open questions', 'Sources'];
const KINDS = ['project', 'notes', 'data', 'config', 'mixed'];
const REDACTED = '[redacted]';
const JSON_OUT = JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR;
const UNIT_RE = '/^[a-z0-9][a-z0-9-]{0,63}$/';
// File names that look like they hold credentials are never read, whatever the config says.
const SECRET_NAME_RE = '/^\.env|(^|[._-])(secrets?|tokens?|credentials?|passw(or)?d|id_(rsa|dsa|ecdsa|ed25519))([._-]|$)|\.(pem|key|p12|pfx|kdbx|keystore)$/i';
// Files a reader looks at first; lower ranks are packed first.
const MANIFESTS = ['package.json', 'go.mod', 'cargo.toml', 'pyproject.toml', 'composer.json', 'makefile', 'flake.nix', 'pkgbuild',
    'dockerfile', 'compose.yaml', 'docker-compose.yml', 'cmakelists.txt', 'setup.py', 'requirements.txt', 'gemfile', 'build.gradle'];

function fail(string $msg, int $code = 1): never
{
    fwrite(STDERR, "wiki: $msg\n");
    exit($code);
}

// ---------------------------------------------------------------- config

/** DEFAULTS overlaid by KOMBINAT_CONFIG (the core's merged module config), every key validated. */
function config(): array
{
    $cfg = DEFAULTS;
    $raw = getenv('KOMBINAT_CONFIG');
    if (is_string($raw) && trim($raw) !== '') {
        $in = json_decode($raw, true);
        if (!is_array($in)) {
            fail('KOMBINAT_CONFIG is not a JSON object', 2);
        }
        $cfg = merge($cfg, $in);
    }
    $int = static function (string $t, string $k, int $min, int $max) use ($cfg): void {
        $v = $cfg[$t][$k] ?? null;
        if (!is_int($v) || $v < $min || $v > $max) {
            fail("config: $t.$k must be an integer from $min to $max", 2);
        }
    };
    $int('raw', 'max_depth', 0, 20);
    $int('raw', 'max_files', 1, 100000);
    $int('raw', 'max_file_kb', 1, 10240);
    $int('pack', 'part_bytes', 2000, 60000);
    $int('pack', 'max_parts', 1, 64);
    $int('pack', 'file_bytes', 200, 60000);
    $int('pack', 'tree_bytes', 200, 20000);
    $int('article', 'max_bytes', 2000, 60000);
    $int('run', 'every_hours', 1, 8760);
    $int('run', 'units', 1, 100);
    $int('run', 'tries', 1, 10);
    foreach (['on', 'allow_sharing'] as $k) {
        if (!is_bool($cfg['run'][$k] ?? null)) {
            fail("config: run.$k must be true or false", 2);
        }
    }
    foreach (['from', 'to'] as $k) {
        if (!is_string($cfg['run'][$k] ?? null) || !preg_match('/^([01]\d|2[0-3]):[0-5]\d$/D', $cfg['run'][$k])) {
            fail("config: run.$k must be a time such as 22:00", 2);
        }
    }
    foreach ([['run', 'agent'], ['modules', 'dispatcher'], ['modules', 'worker'], ['modules', 'fleet']] as [$t, $k]) {
        $v = $cfg[$t][$k] ?? null;
        if (!is_string($v) || (!preg_match('/^[a-z0-9][a-z0-9-]{0,63}$/D', $v) && !($t === 'run' && $v === ''))) {
            fail("config: $t.$k must be a kebab-case name", 2);
        }
    }
    if ($cfg['pack']['tree_bytes'] * 2 > $cfg['pack']['part_bytes']) {
        fail('config: pack.tree_bytes must be at most half of pack.part_bytes', 2);
    }
    foreach ([['raw', 'units'], ['raw', 'exclude'], ['raw', 'extensions'], ['redact', 'patterns'],
        ['gates', 'human_actors'], ['gates', 'tick_actors']] as [$t, $k]) {
        $v = $cfg[$t][$k] ?? null;
        if (!is_array($v) || !array_is_list($v) || array_filter($v, static fn ($s) => !is_string($s)) !== []) {
            fail("config: $t.$k must be a list of strings", 2);
        }
    }
    if (!is_string($cfg['article']['language'] ?? null) || !preg_match('/^[a-z]{2,3}(-[A-Za-z0-9]{2,8})?$/', $cfg['article']['language'])) {
        fail('config: article.language must be a language code such as en or pl', 2);
    }
    $dir = $cfg['article']['dir'] ?? null;
    if (!is_string($dir) || ($dir !== '' && expand_home($dir)[0] !== '/')) {
        fail('config: article.dir must be empty or an absolute (or ~) path', 2);
    }
    foreach ($cfg['redact']['patterns'] as $i => $p) {
        if (@preg_match(regex($p), '') === false) {
            fail("config: redact.patterns[$i] is not a valid pattern", 2);
        }
    }
    return $cfg;
}

/** Tables merge, lists and scalars replace (the core's rule). */
function merge(array $base, array $over): array
{
    foreach ($over as $k => $v) {
        $base[$k] = is_array($v) && is_array($base[$k] ?? null) && !array_is_list($base[$k]) && !array_is_list($v)
            ? merge($base[$k], $v) : $v;
    }
    return $base;
}

function regex(string $p): string
{
    return '~' . str_replace('~', '\~', $p) . '~u';
}

function expand_home(string $p): string
{
    $home = rtrim((string) getenv('HOME'), '/');
    return $home !== '' && ($p === '~' || str_starts_with($p, '~/')) ? $home . substr($p, 1) : $p;
}

function data_dir(): string
{
    $d = getenv('KOMBINAT_DATA');
    if ($d === false || $d === '') {
        fail('KOMBINAT_DATA is not set; the core sets it, standalone runs set it by hand to an absolute directory', 2);
    }
    if ($d[0] !== '/') {
        fail('KOMBINAT_DATA must be an absolute path', 2);
    }
    return rtrim($d, '/');
}

function articles_dir(array $cfg): string
{
    $d = $cfg['article']['dir'];
    return $d === '' ? data_dir() . '/articles' : rtrim(expand_home($d), '/');
}

function ensure_dir(string $d): void
{
    if (!is_dir($d) && !@mkdir($d, 0700, true) && !is_dir($d)) {
        fail("cannot create $d");
    }
}

/** Writes through a temporary file and a rename, so a reader never sees half a file. */
function write_atomic(string $file, string $text): void
{
    ensure_dir(dirname($file));
    $tmp = $file . '.tmp' . getmypid();
    if (@file_put_contents($tmp, $text) === false || !@rename($tmp, $file)) {
        @unlink($tmp);
        fail("cannot write $file");
    }
}

// ---------------------------------------------------------------- units

/** The configured units: id => absolute directory, sorted by id. Ids come from folder names. */
function units(array $cfg): array
{
    $dirs = [];
    foreach ($cfg['raw']['units'] as $u) {
        $p = rtrim(expand_home(trim($u)), '/');
        if ($p === '' || $p[0] !== '/') {
            fail("config: raw.units entry \"$u\" must be absolute or start with ~", 2);
        }
        $hits = preg_match('/[*?\[]/', $p) ? (glob($p, GLOB_ONLYDIR) ?: []) : (is_dir($p) ? [$p] : []);
        foreach ($hits as $h) {
            if (!is_link($h) && hidden_or_secret(basename($h)) === null) {
                $dirs[rtrim($h, '/')] = true;
            }
        }
    }
    $dirs = array_keys($dirs);
    sort($dirs, SORT_STRING);
    $byId = [];
    foreach ($dirs as $d) {
        $byId[slug(basename($d))][] = $d;
    }
    $out = [];
    foreach ($byId as $id => $list) {
        foreach ($list as $d) {
            // Two folders with one name: both get their parent's name in front.
            $key = count($list) > 1 ? slug(basename(dirname($d)) . '-' . basename($d)) : $id;
            $n = 2;
            $base = $key;
            while (isset($out[$key])) {
                $key = substr($base, 0, 60) . '-' . $n++;
            }
            $out[$key] = $d;
        }
    }
    ksort($out, SORT_STRING);
    return $out;
}

function slug(string $name): string
{
    $s = strtolower((string) preg_replace('/[^A-Za-z0-9]+/', '-', $name));
    $s = trim($s, '-');
    return $s === '' ? 'unit' : substr($s, 0, 64);
}

function unit_dir(array $cfg, string $id): string
{
    if (!preg_match(UNIT_RE, $id)) {
        fail("unit \"$id\" must be a kebab-case id from `units`", 2);
    }
    $u = units($cfg);
    return $u[$id] ?? fail("no unit \"$id\"; `units` lists them", 3);
}

/** Why a name is never read, whatever the config says; null when it may be. */
function hidden_or_secret(string $name): ?string
{
    if ($name !== '' && $name[0] === '.') {
        return 'hidden';
    }
    if (strcasecmp($name, 'secrets') === 0) {
        return 'secrets';
    }
    return null;
}

/**
 * The readable text files of a unit: list of [rel, size, mtime], sorted by path; $capped counts the rest
 * once raw.max_files is reached. Hidden paths, `secrets`, secret-shaped names, symlinks and excluded names
 * are never listed.
 */
function walk(string $root, array $cfg, int &$capped): array
{
    $ex = array_map('strtolower', $cfg['raw']['exclude']);
    $exts = array_map('strtolower', $cfg['raw']['extensions']);
    $maxKb = $cfg['raw']['max_file_kb'];
    $max = $cfg['raw']['max_files'];
    $out = [];
    $capped = 0;
    $stack = [['', 0]];
    while ($stack !== []) {
        [$rel, $depth] = array_pop($stack);
        $abs = $rel === '' ? $root : "$root/$rel";
        $names = @scandir($abs);
        if ($names === false) {
            continue;
        }
        $subdirs = [];
        foreach ($names as $n) {
            if ($n === '.' || $n === '..' || hidden_or_secret($n) !== null || in_array(strtolower($n), $ex, true)) {
                continue;
            }
            $r = $rel === '' ? $n : "$rel/$n";
            $p = "$root/$r";
            if (is_link($p)) {
                continue;
            }
            if (is_dir($p)) {
                if ($depth < $cfg['raw']['max_depth']) {
                    $subdirs[] = $r;
                }
                continue;
            }
            $dot = strrpos($n, '.');
            $ext = $dot === false || $dot === 0 ? '' : strtolower(substr($n, $dot + 1));
            if ((!in_array($ext, $exts, true) && !in_array(strtolower($n), MANIFESTS, true)) || preg_match(SECRET_NAME_RE, $n)) {
                continue;
            }
            $st = @stat($p);
            if ($st === false || !is_file($p) || $st['size'] > $maxKb * 1024) {
                continue;
            }
            if (count($out) >= $max) {
                $capped++;
                continue;
            }
            $out[] = [$r, (int) $st['size'], (int) $st['mtime']];
        }
        rsort($subdirs, SORT_STRING);
        foreach ($subdirs as $s) {
            $stack[] = [$s, $depth + 1];
        }
    }
    usort($out, static fn ($a, $b) => strcmp($a[0], $b[0]));
    return $out;
}

/** git output, or null; a repository's own config never starts programs (fsmonitor, hooks). */
function git(string $dir, array $args): ?string
{
    $argv = array_merge(['git', '-C', $dir, '-c', 'core.quotepath=off', '-c', 'core.fsmonitor=false', '-c', 'core.hooksPath=/dev/null'], $args);
    $env = ['GIT_OPTIONAL_LOCKS' => '0', 'GIT_TERMINAL_PROMPT' => '0', 'GIT_CONFIG_NOSYSTEM' => '1'];
    foreach (['PATH', 'HOME', 'LANG', 'LC_ALL', 'TMPDIR'] as $k) {
        if (($v = getenv($k)) !== false) {
            $env[$k] = $v;
        }
    }
    $env['PATH'] ??= '/usr/local/bin:/usr/bin:/bin';
    try {
        $p = proc_open($argv, [0 => ['file', '/dev/null', 'r'], 1 => ['pipe', 'w'], 2 => ['file', '/dev/null', 'w']], $pipes, null, $env);
    } catch (\Throwable) {
        return null;
    }
    if (!is_resource($p)) {
        return null;
    }
    $out = (string) stream_get_contents($pipes[1]);
    fclose($pipes[1]);
    return proc_close($p) === 0 ? $out : null;
}

/**
 * The unit's revision: git HEAD plus a hash of `git status` for a git folder, else a hash of the listed
 * files' paths, sizes and times. An article whose source_rev equals it is fresh.
 */
function revision(string $dir, array $files): string
{
    if (is_dir("$dir/.git") || is_file("$dir/.git")) {
        $head = git($dir, ['rev-parse', '--verify', '-q', 'HEAD']);
        $st = git($dir, ['status', '--porcelain', '-z', '--untracked-files=normal']);
        if ($head !== null && $st !== null) {
            return 'git:' . substr(trim($head), 0, 12) . ($st === '' ? '' : '+' . substr(sha1($st), 0, 8));
        }
    }
    $h = hash_init('sha1');
    foreach ($files as [$rel, $size, $mtime]) {
        hash_update($h, "$rel\0$size\0$mtime\n");
    }
    return 'files:' . substr(hash_final($h), 0, 12);
}

// ---------------------------------------------------------------- text

function is_text(string $s): bool
{
    return !str_contains(substr($s, 0, 8192), "\0") && mb_check_encoding($s, 'UTF-8');
}

/** Replaces secret-shaped text with [redacted]: the built-in shapes, secret assignments, redact.patterns. */
function redact(string $text, array $cfg): string
{
    $keep1 = static fn (array $m): string => $m[1] . REDACTED;
    $rules = [
        ['/-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)/s', REDACTED],
        ['/\b(?:gh[pousr]_|github_pat_)[A-Za-z0-9_]{20,}/', REDACTED],
        ['/\bglpat-[A-Za-z0-9_-]{20,}/', REDACTED],
        ['/\bxox[abeoprs]-[A-Za-z0-9-]{10,}/', REDACTED],
        ['/\bsk-[A-Za-z0-9_-]{20,}/', REDACTED],
        ['/\b[rs]k_(?:live|test)_[A-Za-z0-9]{16,}/', REDACTED],
        ['/\bhf_[A-Za-z0-9]{20,}/', REDACTED],
        ['/\bnpm_[A-Za-z0-9]{30,}/', REDACTED],
        ['/\b(?:AKIA|ASIA)[0-9A-Z]{16}\b/', REDACTED],
        ['/\bAIza[0-9A-Za-z_-]{35}/', REDACTED],
        ['/\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}/', REDACTED],
        ['/\b((?:Bearer|Basic|Token)\s+)[A-Za-z0-9._~+\/=-]{16,}/i', $keep1],
        ['~(\b[a-z][a-z0-9+.-]*://[^\s:/@]+:)[^\s@/]+(?=@)~i', $keep1],
        ['/(\b[A-Za-z0-9_.-]*(?:passw(?:or)?d|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|authorization)[A-Za-z0-9_.-]*["\']?[ \t]*[:=][ \t]*)(?!["\']?\[redacted\])("[^"\n]*"|\'[^\'\n]*\'|[^\s,;]+)/i', $keep1],
    ];
    foreach ($cfg['redact']['patterns'] as $p) {
        $rules[] = [regex($p), REDACTED];
    }
    foreach ($rules as [$re, $to]) {
        $r = is_callable($to) ? preg_replace_callback($re, $to, $text) : preg_replace($re, $to, $text);
        $text = $r ?? $text;
    }
    return $text;
}

/** The first $max bytes of $s, cut at a line end when one is near and never inside a UTF-8 sequence. */
function cut(string $s, int $max): string
{
    if (strlen($s) <= $max) {
        return $s;
    }
    $s = mb_strcut($s, 0, $max, 'UTF-8');
    $nl = strrpos($s, "\n");
    return $nl !== false && $nl > $max * 0.6 ? substr($s, 0, $nl + 1) : $s;
}

// ---------------------------------------------------------------- packs

/** Lower ranks are read first: READMEs, agent and project docs, manifests, other docs, then code. */
function rank(string $rel): array
{
    $name = strtolower(basename($rel));
    $depth = substr_count($rel, '/');
    $ext = pathinfo($name, PATHINFO_EXTENSION);
    $doc = in_array($ext, ['md', 'markdown', 'txt', 'rst', 'org', 'adoc'], true);
    $r = match (true) {
        str_starts_with($name, 'readme') => 0,
        $depth === 0 && in_array($name, ['agents.md', 'claude.md', 'changelog.md', 'todo.md', 'notes.md', 'status.md', 'decisions.md'], true) => 1,
        in_array($name, MANIFESTS, true) && $depth <= 1 => 2,
        $doc && ($depth === 0 || str_starts_with(strtolower($rel), 'docs/')) => 3,
        $doc => 4,
        default => 5,
    };
    return [$r, $depth, $rel];
}

function tree(array $files, int $cap): string
{
    $lines = [];
    $seen = [];
    foreach ($files as [$rel]) {
        $parts = explode('/', $rel);
        for ($i = 1; $i < count($parts); $i++) {
            $d = implode('/', array_slice($parts, 0, $i));
            if (!isset($seen[$d])) {
                $seen[$d] = true;
                $lines[] = str_repeat('  ', $i - 1) . $parts[$i - 1] . '/';
            }
        }
        $lines[] = str_repeat('  ', count($parts) - 1) . end($parts);
    }
    $t = implode("\n", $lines) . "\n";
    if (strlen($t) > $cap) {
        $t = cut($t, $cap - 40) . '… (' . count($files) . " files in all)\n";
    }
    return $t;
}

/**
 * The raw parts of a unit: list of strings, each at most pack.part_bytes, and the files left out once
 * pack.max_parts is full. Part 1 starts with the file tree; every file is cut to pack.file_bytes and redacted.
 */
function parts(string $dir, array $files, array $cfg, array &$omitted): array
{
    $p = $cfg['pack'];
    $ordered = $files;
    usort($ordered, static fn ($a, $b) => rank($a[0]) <=> rank($b[0]));
    $parts = [];
    $cur = "--- TREE ---\n" . tree($files, $p['tree_bytes']);
    $omitted = [];
    foreach ($ordered as [$rel, $size]) {
        $raw = @file_get_contents("$dir/$rel", false, null, 0, $p['file_bytes'] + 4);
        if ($raw === false || !is_text($raw)) {
            continue;
        }
        $body = redact(cut($raw, $p['file_bytes']), $cfg);
        $mark = strlen($raw) > $p['file_bytes'] || $size > strlen($raw) ? ', cut' : '';
        $block = "--- FILE $rel ($size bytes$mark) ---\n" . rtrim($body, "\n") . "\n";
        if (strlen($block) > $p['part_bytes'] - 200) {
            $block = cut($block, $p['part_bytes'] - 200);
        }
        if (strlen($cur) + strlen($block) > $p['part_bytes']) {
            if (count($parts) + 1 >= $p['max_parts']) {
                $omitted[] = $rel;
                continue;
            }
            $parts[] = $cur;
            $cur = '';
        }
        $cur .= $block;
    }
    $parts[] = $cur;
    return $parts;
}

/** The bytes all notes of a unit share in the reduce pack, so it stays one part plus the tree. */
function notes_budget(array $cfg): int
{
    return $cfg['pack']['part_bytes'] - $cfg['pack']['tree_bytes'];
}

/** The task header; NOTES get an equal share of notes_budget, so the reduce pack fits one worker prompt. */
function header(array $cfg, string $task, string $unit, int $k, int $n): string
{
    $max = $task === 'NOTES' ? max(300, intdiv(notes_budget($cfg), $n)) : $cfg['article']['max_bytes'];
    return "task: $task\nunit: $unit\npart: $k/$n\nlanguage: {$cfg['article']['language']}\nmax_bytes: $max\n";
}

function prompt_text(): string
{
    $t = @file_get_contents(dirname(__DIR__) . '/WIKI.md');
    return $t === false ? fail('cannot read WIKI.md') : $t;
}

function notes_dir(string $unit): string
{
    return data_dir() . "/notes/$unit";
}

/** The unit's revision the stored notes of part $k were written from; '' when unknown. */
function notes_rev(string $unit, int $k): string
{
    return trim((string) @file_get_contents(notes_dir($unit) . "/$k.rev"));
}

// ---------------------------------------------------------------- answers

/** Strips what local models wrap around an answer: think blocks, a code fence, chatter before it. */
function clean(string $s): string
{
    $s = str_replace(["\r\n", "\r"], "\n", $s);
    $s = (string) preg_replace('/^\x{FEFF}/u', '', $s);
    $s = (string) preg_replace('/<think>.*?<\/think>/s', '', $s);
    // `ollama run` prints a thinking model's reasoning on stdout between these two lines.
    $s = (string) preg_replace('/^\s*Thinking\.\.\.\n.*?^\.\.\.done thinking\.\n/ms', '', $s);
    $s = trim($s);
    // A fenced answer, with or without chatter around the fence: keep what is inside.
    if (preg_match('/^```[a-z]*\n(.*)\n```\s*$/s', $s, $m) || preg_match('/^```[a-z]*\n(---\n.*?)\n```\s*$/ms', $s, $m)) {
        $s = trim($m[1]);
    }
    return $s;
}

/** Parses an article: [frontmatter fields, body] or a list of problems. */
function parse_article(string $s, array &$problems): array
{
    $problems = [];
    $start = preg_match('/^---\n/m', $s, $m, PREG_OFFSET_CAPTURE) ? $m[0][1] : -1;
    if ($start < 0 || !preg_match('/\n---\n/', $s, $e, PREG_OFFSET_CAPTURE, $start + 3)) {
        $problems[] = 'no frontmatter between two --- lines';
        return [[], ''];
    }
    $end = $e[0][1];
    $fm = [];
    foreach (explode("\n", substr($s, $start + 4, $end - $start - 4)) as $line) {
        if (preg_match('/^([a-z_]+):\s*(.*)$/', trim($line), $kv)) {
            $fm[$kv[1]] = unquote(trim($kv[2]));
        }
    }
    $body = trim(substr($s, $end + 5));
    return [$fm, $body];
}

function unquote(string $v): string
{
    if (strlen($v) >= 2 && $v[0] === '"' && str_ends_with($v, '"')) {
        $d = json_decode($v);
        return is_string($d) ? $d : substr($v, 1, -1);
    }
    return strlen($v) >= 2 && $v[0] === "'" && str_ends_with($v, "'") ? substr($v, 1, -1) : $v;
}

function tags(string $v): array
{
    $v = trim($v, "[] \t");
    $out = [];
    foreach (preg_split('/\s*,\s*/', $v) ?: [] as $t) {
        $t = strtolower(trim(unquote(trim($t)), " #\t"));
        if ($t !== '' && strlen($t) <= 40 && !in_array($t, $out, true)) {
            $out[] = $t;
        }
    }
    return array_slice($out, 0, 16);
}

/** Problems with an article's fields and body; empty when it is valid. */
function validate(array $fm, string $body, array $cfg): array
{
    $p = [];
    foreach (['title', 'summary'] as $k) {
        $v = $fm[$k] ?? '';
        if ($v === '' || strlen($v) > ($k === 'title' ? 200 : 1000) || str_contains($v, "\n")) {
            $p[] = "frontmatter $k is missing, multi-line or too long";
        }
    }
    $at = -1;
    foreach (SECTIONS as $h) {
        if (!preg_match('/^## ' . preg_quote($h, '/') . '\s*$/mi', $body, $m, PREG_OFFSET_CAPTURE)) {
            $p[] = "section \"## $h\" is missing";
            continue;
        }
        if ($m[0][1] < $at) {
            $p[] = "section \"## $h\" is out of order";
        }
        $at = $m[0][1];
    }
    if (strlen($body) > $cfg['article']['max_bytes']) {
        $p[] = 'longer than article.max_bytes (' . strlen($body) . ' > ' . $cfg['article']['max_bytes'] . ')';
    }
    if (!is_text($body)) {
        $p[] = 'not UTF-8 text';
    }
    return $p;
}

function render(array $f, string $body): string
{
    $q = static fn (string $s): string => json_encode($s, JSON_OUT);
    $out = "---\n";
    $out .= 'title: ' . $q($f['title']) . "\n";
    $out .= "unit: {$f['unit']}\n";
    $out .= "kind: {$f['kind']}\n";
    $out .= 'tags: ' . json_encode($f['tags'], JSON_OUT) . "\n";
    $out .= 'summary: ' . $q($f['summary']) . "\n";
    $out .= 'source: ' . $q($f['source']) . "\n";
    $out .= "source_rev: {$f['source_rev']}\n";
    $out .= "generated: {$f['generated']}\n";
    $out .= 'agent: ' . $q($f['agent']) . "\n";
    return $out . "---\n" . $body . "\n";
}

/** The stored article of a unit as [fields, body], or null. */
function stored(array $cfg, string $unit): ?array
{
    $t = @file_get_contents(articles_dir($cfg) . "/$unit.md");
    if ($t === false) {
        return null;
    }
    $p = [];
    $r = parse_article($t, $p);
    return $p === [] ? $r : [[], ''];
}

// ---------------------------------------------------------------- events

/** Appends one event for the core; standalone (KOMBINAT_EVENTS unset) nothing is logged. Never pass raw text. */
function emit(string $verb, string $subject, string $summary, array $payload): void
{
    $file = getenv('KOMBINAT_EVENTS');
    if ($file === false || $file === '') {
        return;
    }
    $line = json_encode(['action' => "wiki.$verb", 'subject' => $subject, 'summary' => $summary, 'payload' => (object) $payload], JSON_OUT);
    file_put_contents($file, $line . "\n", FILE_APPEND | LOCK_EX);
}

// ---------------------------------------------------------------- commands

/** Flags of the form --name VALUE or --name (boolean); everything else stays positional. */
function flags(array $args, array $valued, array $bools): array
{
    $f = [];
    $pos = [];
    for ($i = 0; $i < count($args); $i++) {
        $a = $args[$i];
        if ($a === '--') {
            array_push($pos, ...array_slice($args, $i + 1));
            break;
        }
        if (str_starts_with($a, '--') && $a !== '--') {
            $name = substr($a, 2);
            if (in_array($name, $bools, true)) {
                $f[$name] = true;
            } elseif (in_array($name, $valued, true)) {
                if (!isset($args[$i + 1])) {
                    fail("--$name needs a value", 2);
                }
                $f[$name] = $args[++$i];
            } else {
                fail("unknown flag --$name", 2);
            }
            continue;
        }
        $pos[] = $a;
    }
    return [$f, $pos];
}

function unit_rows(array $cfg): array
{
    $rows = [];
    foreach (units($cfg) as $id => $dir) {
        $id = (string) $id; // PHP turns a folder named 2024 into an integer key
        $capped = 0;
        $files = walk($dir, $cfg, $capped);
        $rev = revision($dir, $files);
        $art = stored($cfg, $id);
        $state = $art === null ? 'new' : (($art[0]['source_rev'] ?? '') === $rev ? 'fresh' : 'stale');
        $rows[] = ['unit' => $id, 'state' => $state, 'files' => count($files), 'capped' => $capped, 'rev' => $rev, 'dir' => $dir];
    }
    return $rows;
}

function cmd_units(array $cfg, array $args): void
{
    [$f] = flags($args, [], ['json']);
    $rows = unit_rows($cfg);
    if (isset($f['json'])) {
        echo json_encode($rows, JSON_OUT | JSON_PRETTY_PRINT), "\n";
        return;
    }
    if ($rows === []) {
        echo "no units: list raw folders in raw.units (config/wiki.local.toml)\n";
        return;
    }
    printf("%-28s %-6s %6s  %s\n", 'UNIT', 'STATE', 'FILES', 'DIR');
    foreach ($rows as $r) {
        printf("%-28s %-6s %6d  %s\n", $r['unit'], $r['state'], $r['files'], $r['dir']);
    }
}

function cmd_pack(array $cfg, array $args): void
{
    [$f, $pos] = flags($args, ['part'], ['reduce', 'data-only']);
    if (count($pos) !== 1) {
        fail('usage: pack UNIT [--part K] [--reduce] [--data-only]', 2);
    }
    $k = (int) ($f['part'] ?? 1);
    if ((string) $k !== (string) ($f['part'] ?? 1)) {
        fail('--part must be a number', 2);
    }
    echo pack_text($cfg, $pos[0], unit_dir($cfg, $pos[0]), $k, isset($f['reduce']), isset($f['data-only']));
}

/** The input for one agent: the prompt, the task header and part $k of the raw data, or with $reduce all notes. */
function pack_text(array $cfg, string $unit, string $dir, int $k, bool $reduce, bool $dataOnly): string
{
    $capped = 0;
    $files = walk($dir, $cfg, $capped);
    $omitted = [];
    $parts = parts($dir, $files, $cfg, $omitted);
    $n = count($parts);
    if ($reduce) {
        if ($n === 1) {
            fail("unit $unit fits one part: pack it without --reduce", 2);
        }
        $notes = '';
        $missing = [];
        $old = [];
        $rev = revision($dir, $files);
        for ($k = 1; $k <= $n; $k++) {
            $t = @file_get_contents(notes_dir($unit) . "/$k.md");
            if ($t === false) {
                $missing[] = $k;
                continue;
            }
            if (notes_rev($unit, $k) !== $rev) {
                $old[] = $k;
            }
            $notes .= "--- NOTES part $k ---\n" . rtrim($t) . "\n";
        }
        if ($missing !== []) {
            fail("notes missing for part " . implode(', ', $missing) . " of $n: pack --part K, then put $unit --part K", 2);
        }
        if ($old !== []) {
            fail("notes of part " . implode(', ', $old) . " of $n were written before $unit changed: pack and put those parts again", 2);
        }
        $data = "--- TREE ---\n" . tree($files, $cfg['pack']['tree_bytes']) . cut($notes, notes_budget($cfg));
        $head = header($cfg, 'ARTICLE', $unit, $n, $n);
    } else {
        if ($k < 1 || $k > $n) {
            fail("--part must be 1 to $n for unit $unit", 2);
        }
        $data = $parts[$k - 1];
        if ($k === $n && ($omitted !== [] || $capped > 0)) {
            $data .= '--- OMITTED --- ' . (count($omitted) + $capped) . " files did not fit\n";
        }
        $head = header($cfg, $n === 1 ? 'ARTICLE' : 'NOTES', $unit, $k, $n);
    }
    return ($dataOnly ? '' : rtrim(prompt_text()) . "\n\n") . $head . "=== BEGIN RAW DATA ===\n" . $data . "=== END RAW DATA ===\n";
}

function read_input(array $pos): string
{
    $src = $pos[1] ?? '-';
    return (string) ($src === '-' ? stream_get_contents(STDIN) : @file_get_contents($src));
}

/**
 * The one way an agent's answer gets in, for `put` and for the scheduled run: cleans, validates, redacts,
 * stamps and stores it. $part 0 is the article, else the notes of that part; $rev is the unit's revision the
 * answer was written from. Returns the problems and writes nothing when there are any.
 */
function accept(array $cfg, string $unit, string $dir, int $part, string $agent, string $answer, string $rev): array
{
    if (trim($answer) === '') {
        return ['the answer is empty'];
    }
    if (strlen($answer) > 262144) {
        return ['the answer is larger than 256 KiB'];
    }
    $text = clean($answer);
    if (!is_text($text)) {
        return ['the answer is not UTF-8 text'];
    }
    if ($part > 0) {
        if (!preg_match('/^NOTES part \d+\/\d+\s*$/m', $text, $m, PREG_OFFSET_CAPTURE)) {
            return ['notes must start with the line "NOTES part K/N"'];
        }
        $text = substr($text, $m[0][1]);
        if (strlen($text) > $cfg['article']['max_bytes']) {
            return ['notes are longer than article.max_bytes'];
        }
        write_atomic(notes_dir($unit) . "/$part.md", redact($text, $cfg) . "\n");
        // `pack --reduce` refuses notes written before the unit changed.
        write_atomic(notes_dir($unit) . "/$part.rev", "$rev\n");
        emit('notes.written', "unit/$unit", "notes for part $part of $unit", ['part' => $part, 'bytes' => strlen($text), 'agent' => $agent]);
        return [];
    }
    $problems = [];
    [$fm, $body] = parse_article($text, $problems);
    if ($problems === []) {
        if (!preg_match('/^# \S/m', $body)) {
            $body = '# ' . ($fm['title'] ?? $unit) . "\n\n" . $body;
        }
        $problems = validate($fm, $body, $cfg);
    }
    if ($problems !== []) {
        return $problems;
    }
    $fields = [
        'title' => redact($fm['title'], $cfg), 'unit' => $unit,
        'kind' => in_array($fm['kind'] ?? '', KINDS, true) ? $fm['kind'] : 'mixed',
        'tags' => tags($fm['tags'] ?? ''), 'summary' => redact($fm['summary'], $cfg),
        'source' => $dir, 'source_rev' => $rev, 'generated' => gmdate('Y-m-d\TH:i:s\Z'), 'agent' => $agent,
    ];
    write_atomic(articles_dir($cfg) . "/$unit.md", render($fields, redact($body, $cfg)));
    // The notes served this article; the next one starts from fresh parts.
    foreach (glob(notes_dir($unit) . '/*.{md,rev}', GLOB_BRACE) ?: [] as $old) {
        @unlink($old);
    }
    @rmdir(notes_dir($unit));
    emit('article.written', "unit/$unit", "article for $unit", ['bytes' => strlen($body), 'agent' => $agent, 'rev' => $rev]);
    return [];
}

function cmd_put(array $cfg, array $args): void
{
    [$f, $pos] = flags($args, ['part', 'agent'], []);
    if (count($pos) < 1 || count($pos) > 2) {
        fail('usage: put UNIT [--part K] [--agent NAME] [FILE|-]', 2);
    }
    $unit = $pos[0];
    $dir = unit_dir($cfg, $unit);
    $agent = (string) ($f['agent'] ?? (getenv('KOMBINAT_ACTOR') ?: 'unknown'));
    if (!preg_match('/^[A-Za-z0-9][A-Za-z0-9._:@-]{0,63}$/', $agent)) {
        fail('--agent must be a short name', 2);
    }
    $k = (int) ($f['part'] ?? 0);
    if (isset($f['part']) && ((string) $k !== $f['part'] || $k < 1 || $k > 64)) {
        fail('--part must be a number from 1 to 64', 2);
    }
    $answer = read_input($pos);
    $capped = 0;
    $problems = accept($cfg, $unit, $dir, $k, $agent, $answer, revision($dir, walk($dir, $cfg, $capped)));
    if ($problems !== []) {
        fail(($k > 0 ? 'the notes are' : 'the article is') . " not valid:\n  - " . implode("\n  - ", $problems), 2);
    }
    echo $k > 0 ? "stored notes part $k for $unit\n" : 'stored ' . articles_dir($cfg) . "/$unit.md\n";
}

function cmd_check(array $cfg, array $args): void
{
    [$f, $pos] = flags($args, [], ['json']);
    $dir = articles_dir($cfg);
    $ids = $pos;
    if ($ids === []) {
        foreach (glob("$dir/*.md") ?: [] as $file) {
            $ids[] = basename($file, '.md');
        }
    }
    $report = [];
    $bad = 0;
    foreach ($ids as $id) {
        if (!preg_match(UNIT_RE, $id)) {
            fail("unit \"$id\" must be a kebab-case id", 2);
        }
        $t = @file_get_contents("$dir/$id.md");
        $p = [];
        if ($t === false) {
            $p = ['no article'];
        } else {
            [$fm, $body] = parse_article($t, $p);
            if ($p === []) {
                $p = validate($fm, $body, $cfg);
                foreach (['unit', 'source', 'source_rev', 'generated', 'agent'] as $k) {
                    if (($fm[$k] ?? '') === '') {
                        $p[] = "frontmatter $k is missing (stamped by put)";
                    }
                }
            }
        }
        $bad += $p === [] ? 0 : 1;
        $report[] = ['unit' => $id, 'ok' => $p === [], 'problems' => $p];
    }
    if (isset($f['json'])) {
        echo json_encode($report, JSON_OUT | JSON_PRETTY_PRINT), "\n";
    } else {
        foreach ($report as $r) {
            echo $r['ok'] ? "ok   {$r['unit']}\n" : "bad  {$r['unit']}: " . implode('; ', $r['problems']) . "\n";
        }
        echo count($report) . " articles, $bad with problems\n";
    }
    exit($bad > 0 ? 2 : 0);
}

function cmd_status(array $cfg, array $args): void
{
    [$f] = flags($args, [], ['json']);
    $rows = unit_rows($cfg);
    $dir = articles_dir($cfg);
    $articles = array_map(static fn ($p) => basename($p, '.md'), glob("$dir/*.md") ?: []);
    $known = array_column($rows, 'unit');
    $count = static fn (string $s) => count(array_filter($rows, static fn ($r) => $r['state'] === $s));
    $st = [
        'units' => count($rows), 'new' => $count('new'), 'stale' => $count('stale'), 'fresh' => $count('fresh'),
        'articles' => count($articles), 'orphans' => array_values(array_diff($articles, $known)),
        'notes' => count(glob(data_dir() . '/notes/*', GLOB_ONLYDIR) ?: []), 'articles_dir' => $dir,
        'run' => run_status($cfg),
    ];
    if (isset($f['json'])) {
        echo json_encode($st, JSON_OUT | JSON_PRETTY_PRINT), "\n";
        return;
    }
    echo "wiki status\n";
    echo "  units: {$st['units']} ({$st['new']} new, {$st['stale']} stale, {$st['fresh']} fresh)\n";
    echo "  articles: {$st['articles']} in $dir\n";
    if ($st['orphans'] !== []) {
        echo '  orphans (no unit any more): ' . implode(', ', $st['orphans']) . "\n";
    }
    echo "  units with notes: {$st['notes']}\n";
    $run = $st['run'];
    echo '  scheduled run: ' . ($run['on'] ? 'on, agent ' . ($run['agent'] ?: 'a local model') : 'off (run.on)') . "\n";
    if ($run['round'] !== null) {
        echo '    round: ' . count($run['round']['written']) . ' written, ' . count($run['round']['failed']) . ' failed, left: ' . implode(', ', $run['round']['left']) . "\n";
    }
    if ($run['job'] !== null) {
        echo "    waiting for {$run['job']['agent']}: {$run['job']['unit']} " . ($run['job']['part'] > 0 ? "part {$run['job']['part']}" : 'article')
            . " (dispatch {$run['job']['dispatch']}, sent {$run['job']['sent_at']})\n";
    }
    if ($run['last'] !== null) {
        echo "    last round ended {$run['last']['finished']}: written " . (implode(', ', $run['last']['written']) ?: 'nothing')
            . '; failed ' . (implode(', ', $run['last']['failed']) ?: 'nothing') . "\n";
    }
    echo "  index them: kombinat module run memory5 -- source add wiki $dir --mode folder --about \"wiki articles\"\n";
}

function main(array $argv): void
{
    $args = array_slice($argv, 1);
    if (($args[0] ?? '') === '--') {
        array_shift($args);
    }
    $cmd = array_shift($args) ?? 'help';
    if ($cmd === 'help' || $cmd === '--help' || $cmd === '-h') {
        echo USAGE, "\n";
        return;
    }
    $cfg = config();
    match ($cmd) {
        'units', 'plan' => cmd_units($cfg, $args),
        'prompt' => print(prompt_text()),
        'pack' => cmd_pack($cfg, $args),
        'put' => cmd_put($cfg, $args),
        'check' => cmd_check($cfg, $args),
        'status' => cmd_status($cfg, $args),
        'tick' => cmd_tick($cfg, $args),
        'config' => print(json_encode($cfg, JSON_OUT) . "\n"),
        default => fail("unknown command \"$cmd\"; try help", 2),
    };
}

main($argv);
