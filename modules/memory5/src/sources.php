<?php
// Memory 5 sources: what the human asked to index besides index.files — folders and globs
// (each child folder a project), single files, web pages and keywords — each with a
// description and rules. A source is scanned only when it is due, resumes where the last
// run's budget ran out, and skips a git project whose HEAD and status did not move.
declare(strict_types=1);

namespace Memory5;

const SOURCE_KINDS = ['path', 'url', 'keyword'];
const SOURCE_MODES = ['auto', 'projects', 'folder'];
const BUILTIN = 'kombinat';
/** Hidden directories a source may never name as (or inside) its root. */
const DENY_HIDDEN = ['.ssh', '.gnupg', '.password-store', '.aws', '.kube', '.docker', '.mozilla', '.thunderbird', '.pki',
    '.netrc', '.git-credentials', '.local/share/keyrings', '.config/google-chrome', '.config/chromium',
    '.config/BraveSoftware', '.config/vivaldi', '.config/gh', '.config/rclone', '.var/app'];
/** Rule fields a source may set; everything else comes from source_defaults. */
const RULE_KEYS = ['mode', 'preset', 'include', 'exclude', 'extensions', 'max_depth', 'max_files', 'max_total_files',
    'max_file_kb', 'every', 'follow', 'max_pages', 'roots'];

// ---------------------------------------------------------------- definitions

function human_actor(Ctx $x): bool
{
    $a = getenv('KOMBINAT_ACTOR');
    return $a === false || $a === '' || in_array($a, $x->get('gates.human_actors', 'list'), true);
}

function require_human(Ctx $x, string $what): void
{
    if (!human_actor($x)) {
        fail("$what is the human's (gates.human_actors): a source makes its files readable to every caller of this module", 7);
    }
}

function expand_home(string $p): string
{
    if ($p === '~' || str_starts_with($p, '~/')) {
        $home = getenv('HOME');
        if ($home === false || $home === '' || $home[0] !== '/') {
            fail('HOME is not set; a source path with ~ needs it', 2);
        }
        return rtrim($home, '/') . substr($p, 1);
    }
    return $p;
}

function parse_every(string $s, int $min): int
{
    if (!preg_match('/^([1-9]\d{0,4})([mhdw])$/', $s, $m)) {
        fail("every: \"$s\" is not a duration like 15m, 6h, 1d or 2w", 2);
    }
    $sec = (int) $m[1] * ['m' => 60, 'h' => 3600, 'd' => 86400, 'w' => 604800][$m[2]];
    if ($sec < $min) {
        fail("every: \"$s\" is shorter than source_defaults.min_every", 2);
    }
    return $sec;
}

/** The Kombinat root, when KOMBINAT_DATA is ROOT/var/modules/memory5 and ROOT looks like one. */
function kombinat_root(Ctx $x): ?string
{
    $d = $x->data;
    if (basename($d) !== 'memory5' || basename(dirname($d)) !== 'modules' || basename(dirname($d, 2)) !== 'var') {
        return null;
    }
    $root = dirname($d, 3);
    return is_dir("$root/modules") && is_dir("$root/config") ? $root : null;
}

/** A hidden root component on the denylist, or null. */
function denied_root(string $path): ?string
{
    $home = rtrim((string) getenv('HOME'), '/');
    foreach ([$path, (string) realpath($path)] as $p) {
        if ($p === '') {
            continue;
        }
        $rel = $home !== '' && str_starts_with($p, "$home/") ? substr($p, strlen($home) + 1) : ltrim($p, '/');
        foreach (DENY_HIDDEN as $d) {
            if ($rel === $d || str_starts_with($rel, "$d/") || str_contains("/$rel/", "/$d/")) {
                return "$d is never indexed";
            }
        }
    }
    return null;
}

/** Checks and normalises one source definition (from the table, the config or the CLI). */
function source_norm(Ctx $x, array $s, string $origin): array
{
    $id = (string) ($s['id'] ?? $s['name'] ?? '');
    if (!preg_match('/^[a-z0-9][a-z0-9-]{0,47}$/', $id)) {
        fail("source id \"$id\" must be kebab-case, 1–48 characters", 2);
    }
    $target = trim((string) ($s['target'] ?? ''));
    if ($target === '' || strlen($target) > 1024 || !is_text($target) || preg_match('/[\x00-\x1F]/', $target)) {
        fail("source $id: target must be one line of text", 2);
    }
    $kind = (string) ($s['kind'] ?? '');
    if ($kind === '') {
        $kind = preg_match('#^https?://#i', $target) ? 'url' : (preg_match('#^[~/]#', $target) ? 'path' : 'keyword');
    }
    if (!in_array($kind, SOURCE_KINDS, true)) {
        fail("source $id: kind must be one of " . implode(', ', SOURCE_KINDS), 2);
    }
    if ($kind === 'path' && !preg_match('#^[~/]#', $target)) {
        fail("source $id: a path target is absolute or starts with ~", 2);
    }
    if ($kind === 'url') {
        $u = parse_url($target);
        if (!in_array(strtolower((string) ($u['scheme'] ?? '')), ['http', 'https'], true) || ($u['host'] ?? '') === '') {
            fail("source $id: a url target is an http(s) URL", 2);
        }
    }
    $about = (string) ($s['about'] ?? $s['description'] ?? '');
    if (strlen($about) > 1000 || !is_text($about)) {
        fail("source $id: about holds at most 1000 bytes of text", 2);
    }
    $rules = [];
    foreach (is_array($s['rules'] ?? null) ? $s['rules'] : $s as $k => $v) {
        if (in_array($k, RULE_KEYS, true) && $v !== null) {
            $rules[$k] = $v;
        }
    }
    foreach (['include', 'exclude', 'extensions', 'roots'] as $k) {
        if (isset($rules[$k]) && (!is_array($rules[$k]) || !array_is_list($rules[$k]) || array_filter($rules[$k], 'is_string') !== $rules[$k])) {
            fail("source $id: $k must be a list of strings", 2);
        }
    }
    foreach (['max_depth' => [0, 20], 'max_files' => [1, 100000], 'max_total_files' => [1, 1000000], 'max_file_kb' => [1, 10240],
        'follow' => [0, 3], 'max_pages' => [1, 1000]] as $k => [$lo, $hi]) {
        if (isset($rules[$k]) && (!is_int($rules[$k]) || $rules[$k] < $lo || $rules[$k] > $hi)) {
            fail("source $id: $k must be an integer $lo–$hi", 2);
        }
    }
    if (isset($rules['mode']) && !in_array($rules['mode'], SOURCE_MODES, true)) {
        fail("source $id: mode must be one of " . implode(', ', SOURCE_MODES), 2);
    }
    if (isset($rules['preset']) && !is_array($x->cfg['source_presets'][$rules['preset']] ?? null)) {
        fail("source $id: preset must be one of " . implode(', ', array_keys($x->cfg['source_presets'] ?? [])), 2);
    }
    if (isset($rules['every'])) {
        parse_every((string) $rules['every'], min_every($x));
    }
    return ['id' => $id, 'kind' => $kind, 'target' => $target, 'about' => $about, 'rules' => $rules,
        'enabled' => (bool) ($s['enabled'] ?? true), 'origin' => $origin,
        'updated_at' => (string) ($s['updated_at'] ?? ''), 'updated_by' => (string) ($s['updated_by'] ?? '')];
}

function min_every(Ctx $x): int
{
    static $m = null;
    return $m ??= parse_every($x->get('source_defaults.min_every', 'string'), 60);
}

/** Rules with every default filled in, as one source's scan uses them. */
function source_rules(Ctx $x, array $s): array
{
    $d = $x->cfg['source_defaults'];
    $preset = (string) ($s['rules']['preset'] ?? $d['preset']);
    $p = $x->cfg['source_presets'][$preset] ?? [];
    $r = [
        'mode' => 'auto', 'preset' => $preset,
        'include' => $p['include'] ?? ['*.md'], 'exclude' => $d['exclude'], 'extensions' => $p['extensions'] ?? ['md'],
        'max_depth' => $d['max_depth'], 'max_files' => $d['max_files'], 'max_total_files' => $d['max_total_files'],
        'max_file_kb' => $d['max_file_kb'], 'every' => $d['every_' . $s['kind']], 'follow' => 0,
        'max_pages' => $d['url_max_pages'], 'roots' => $d['keyword_roots'],
    ];
    foreach ($s['rules'] as $k => $v) {
        $r[$k] = $v;
    }
    $r['every_seconds'] = parse_every((string) $r['every'], min_every($x));
    return $r;
}

/** Every source: the built-in Kombinat root, the config's [[sources]], then the editor's table. */
function all_sources(Ctx $x): array
{
    $out = [];
    if ($x->get('index.kombinat_root', 'bool') && ($root = kombinat_root($x)) !== null) {
        $b = $x->cfg['source_builtin'];
        $out[BUILTIN] = source_norm($x, ['id' => BUILTIN, 'kind' => 'path', 'target' => $root, 'about' => $b['about'],
            'rules' => ['mode' => 'folder', 'include' => $b['include'], 'exclude' => $b['exclude'], 'extensions' => $b['extensions'],
                'max_depth' => $b['max_depth'], 'every' => $b['every']]], 'builtin');
    }
    $cfg = $x->cfg['sources'] ?? [];
    if (!is_array($cfg) || !array_is_list($cfg)) {
        fail('config: sources must be an array of tables ([[sources]])', 2);
    }
    foreach ($cfg as $s) {
        if (!is_array($s)) {
            fail('config: every [[sources]] entry is a table', 2);
        }
        $n = source_norm($x, $s, 'config');
        $out[$n['id']] ??= $n;
    }
    foreach ($x->db()->query('SELECT * FROM sources ORDER BY id')->fetchAll(\PDO::FETCH_ASSOC) as $row) {
        $row['rules'] = json_decode((string) $row['rules'], true) ?: [];
        $row['enabled'] = (bool) $row['enabled'];
        try {
            $n = source_norm($x, $row, 'editor');
        } catch (Fail $e) {
            continue; // a row the current rules refuse is shown by `source list` with its error, never scanned
        }
        $out[$n['id']] ??= $n;
    }
    return $out;
}

function source_sig(Ctx $x, array $s): string
{
    $r = source_rules($x, $s);
    unset($r['every'], $r['every_seconds']);
    return sha1(json_encode([$s['kind'], $s['target'], $r, index_sig($x)], JSON_THROW_ON_ERROR));
}

// ---------------------------------------------------------------- matching

/** A glob (*, ?, ** across folders) as a regex; a pattern without / matches the base name at any depth. */
function glob_re(string $g): string
{
    $re = '';
    $n = strlen($g);
    for ($i = 0; $i < $n; $i++) {
        $c = $g[$i];
        if ($c === '*' && ($g[$i + 1] ?? '') === '*') {
            $i++;
            if (($g[$i + 1] ?? '') === '/') {
                $i++;
                $re .= '(?:.*/)?';
            } else {
                $re .= '.*';
            }
        } elseif ($c === '*') {
            $re .= '[^/]*';
        } elseif ($c === '?') {
            $re .= '[^/]';
        } else {
            $re .= preg_quote($c, '#');
        }
    }
    return '#^' . $re . '$#i';
}

function glob_any(array $globs, string $rel): bool
{
    foreach ($globs as $g) {
        $subject = str_contains($g, '/') ? $rel : basename($rel);
        if (preg_match(glob_re($g), $subject)) {
            return true;
        }
    }
    return false;
}

/** Why a file inside a unit is not taken (null: take it). $rel is relative to the unit root. */
function rule_skip(array $r, string $rel): ?string
{
    if (substr_count($rel, '/') > $r['max_depth']) {
        return 'deeper than max_depth';
    }
    foreach (explode('/', $rel) as $part) {
        if ($part === '' || $part[0] === '.') {
            return 'hidden path';
        }
    }
    if (glob_any($r['exclude'], $rel)) {
        return 'matches exclude';
    }
    $ext = strtolower(pathinfo($rel, PATHINFO_EXTENSION));
    if (!in_array($ext, array_map('strtolower', $r['extensions']), true)) {
        return 'extension not listed';
    }
    return glob_any($r['include'], $rel) ? null : 'not in include';
}

// ---------------------------------------------------------------- units

/** argv run without a shell, minimal env, bounded time; stdout or null. */
function git(string $dir, array $args, ?string &$err): ?string
{
    // core.fsmonitor and hooks never run: a repository's own config must not start programs here.
    return run_cmd(array_merge(['git', '-C', $dir, '-c', 'core.quotepath=off', '-c', 'core.fsmonitor=false', '-c', 'core.hooksPath=/dev/null'], $args), '', 20, $err, 'git',
        ['GIT_OPTIONAL_LOCKS' => '0', 'GIT_TERMINAL_PROMPT' => '0', 'GIT_CONFIG_NOSYSTEM' => '1']);
}

/**
 * The units of a path source: [root dir, label, depth cap override or null] per project, sorted.
 * A file match is its own unit (dir = its folder, only that file).
 */
function path_units(Ctx $x, array $s, array $r, array &$notes): array
{
    $target = expand_home($s['target']);
    if (($why = denied_root($target)) !== null) {
        $notes[] = "refused: $why";
        return [];
    }
    $matches = preg_match('/[*?\[]/', $target) ? (glob($target, GLOB_MARK) ?: []) : (file_exists($target) ? [$target] : []);
    if ($matches === []) {
        $notes[] = 'nothing matches the target';
    }
    sort($matches, SORT_STRING);
    $units = [];
    foreach ($matches as $m) {
        $m = rtrim($m, '/');
        if ($m === '') {
            continue;
        }
        if (($why = denied_root($m)) !== null || hard_exclusion($m, dirname($m)) === 'inside a secrets directory') {
            $notes[] = "$m refused: " . ($why ?? 'secrets');
            continue;
        }
        if (is_file($m)) {
            $units[] = ['dir' => dirname($m), 'only' => basename($m), 'label' => $m];
            continue;
        }
        if (!is_dir($m) || is_link($m)) {
            continue;
        }
        $mode = $r['mode'];
        if ($mode === 'auto') {
            $mode = file_exists("$m/.git") ? 'folder' : 'projects';
        }
        if ($mode === 'folder') {
            $units[] = ['dir' => $m, 'label' => $m];
            continue;
        }
        $units[] = ['dir' => $m, 'label' => "$m (top level)", 'depth' => 0];
        $kids = [];
        foreach (@scandir($m) ?: [] as $k) {
            if ($k[0] !== '.' && is_dir("$m/$k") && !is_link("$m/$k") && !glob_any($r['exclude'], "$k/")) {
                $kids[] = "$m/$k";
            }
        }
        foreach ($kids as $k) {
            $units[] = ['dir' => $k, 'label' => $k];
        }
    }
    return $units;
}

/** Keyword units: folders and files under the roots whose names hold a term, found by a bounded walk. */
function keyword_units(Ctx $x, array $s, array $r, array &$notes): array
{
    $terms = array_values(array_filter(array_map(static fn ($t) => norm(trim($t)), explode(',', $s['target'])), static fn ($t) => strlen($t) >= 3));
    if ($terms === []) {
        $notes[] = 'no term of 3 or more characters';
        return [];
    }
    $maxDirs = $x->int('source_defaults.keyword_max_dirs', 1);
    $depth = $x->int('source_defaults.keyword_depth', 0);
    $skip = array_values(array_filter(array_map(static fn ($g) => preg_replace('#^\*\*/|/\*\*$#', '', $g), $r['exclude']),
        static fn ($n) => !str_contains($n, '/') && !str_contains($n, '*')));
    $hit = static function (string $name) use ($terms): bool {
        $n = norm($name);
        foreach ($terms as $t) {
            if (str_contains($n, $t)) {
                return true;
            }
        }
        return false;
    };
    $units = [];
    $files = [];
    $seen = 0;
    foreach ($r['roots'] as $root) {
        $root = rtrim(expand_home($root), '/');
        if (!is_dir($root) || denied_root($root) !== null) {
            continue;
        }
        $queue = [[$root, 0]];
        while ($queue !== [] && $seen < $maxDirs) {
            [$dir, $d] = array_shift($queue);
            $seen++;
            $list = @scandir($dir) ?: [];
            foreach ($list as $e) {
                if ($e[0] === '.' || in_array($e, $skip, true) || strcasecmp($e, 'secrets') === 0) {
                    continue;
                }
                $p = "$dir/$e";
                if (is_link($p)) {
                    continue;
                }
                if (is_dir($p)) {
                    if ($hit($e)) {
                        $units[] = ['dir' => $p, 'label' => $p];
                    } elseif ($d < $depth) {
                        $queue[] = [$p, $d + 1];
                    }
                } elseif ($hit($e) && rule_skip(['max_depth' => 0, 'exclude' => [], 'extensions' => $r['extensions'], 'include' => ['*']], $e) === null) {
                    $files[] = $p;
                }
            }
        }
    }
    if ($seen >= $maxDirs) {
        $notes[] = "walk stopped at source_defaults.keyword_max_dirs ($maxDirs folders)";
    }
    sort($files, SORT_STRING);
    usort($units, static fn ($a, $b) => strcmp($a['dir'], $b['dir']));
    foreach ($files as $f) {
        $units[] = ['dir' => dirname($f), 'only' => basename($f), 'label' => $f];
    }
    return $units;
}

/** A git project's change key and (unless $keyOnly) its file list; null when git cannot read it (then it is walked). */
function git_list(string $dir, array $u, bool $keyOnly): ?array
{
    $head = git($dir, ['rev-parse', '--verify', '-q', 'HEAD'], $err) ?? '';
    $st = git($dir, ['status', '--porcelain', '-z', '--untracked-files=normal'], $err);
    if ($st === null) {
        return null;
    }
    $key = 'git:' . trim($head) . ':' . sha1($st) . ':' . (int) ($u['depth'] ?? -1);
    if ($keyOnly) {
        return ['key' => $key, 'rels' => []];
    }
    $ls = git($dir, ['ls-files', '-z', '--cached', '--others', '--exclude-standard'], $err);
    if ($ls === null) {
        return null;
    }
    $rels = array_values(array_unique(array_filter(explode("\0", $ls), 'strlen')));
    sort($rels, SORT_STRING);
    return ['key' => $key, 'rels' => $rels];
}

/**
 * Lists one unit's files and its change key. A git project lists `git ls-files` (so .gitignore keeps
 * node_modules and builds out) and its key is HEAD plus the status; other folders are walked.
 * @return array{key: string, files: list<array{0:string,1:string}>, skipped: int, capped: int, error: string}
 */
function unit_files(Ctx $x, array $u, array $r, bool $keyOnly = false): array
{
    $dir = realpath($u['dir']);
    $out = ['key' => '', 'files' => [], 'skipped' => 0, 'capped' => 0, 'error' => ''];
    if ($dir === false || !is_dir($dir)) {
        $out['error'] = 'gone';
        return $out;
    }
    $r['max_depth'] = $u['depth'] ?? $r['max_depth'];
    $rels = [];
    if (isset($u['only'])) {
        $p = "$dir/{$u['only']}";
        $st = @stat($p);
        $out['key'] = 'file:' . ($st ? $st['mtime'] . ':' . $st['size'] : 'gone');
        $rels = [$u['only']];
        $r['include'] = ['*'];
        $r['extensions'][] = strtolower(pathinfo($u['only'], PATHINFO_EXTENSION));
        $r['max_depth'] = 0;
    } elseif ((is_dir("$dir/.git") || is_file("$dir/.git")) && ($g = git_list($dir, $u, $keyOnly)) !== null) {
        $out['key'] = $g['key'];
        if ($keyOnly) {
            return $out;
        }
        $rels = $g['rels'];
    } else {
        if ($keyOnly) {
            return $out;
        }
        $stack = [['', 0]];
        while ($stack !== []) {
            [$rel, $d] = array_pop($stack);
            $list = @scandir($rel === '' ? $dir : "$dir/$rel") ?: [];
            foreach ($list as $e) {
                if ($e[0] === '.') {
                    continue;
                }
                $relE = $rel === '' ? $e : "$rel/$e";
                $p = "$dir/$relE";
                if (is_dir($p)) {
                    if (!is_link($p) && $d < $r['max_depth'] && strcasecmp($e, 'secrets') !== 0 && !glob_any($r['exclude'], "$relE/x")) {
                        $stack[] = [$relE, $d + 1];
                    }
                } else {
                    $rels[] = $relE;
                }
            }
        }
        sort($rels, SORT_STRING);
    }
    $maxBytes = $r['max_file_kb'] * 1024;
    $sigParts = [];
    foreach ($rels as $rel) {
        if (rule_skip($r, $rel) !== null) {
            continue;
        }
        $p = "$dir/$rel";
        $real = realpath($p);
        if ($real === false || !is_file($real) || !str_starts_with($real, "$dir/") || hard_exclusion($p, $dir) !== null
            || hard_exclusion($real, $dir) !== null) {
            $out['skipped']++;
            continue;
        }
        if (filesize($real) > $maxBytes) {
            $out['skipped']++;
            continue;
        }
        if (count($out['files']) >= $r['max_files']) {
            $out['capped']++;
            continue;
        }
        $out['files'][] = [$real, basename($dir) . '/' . $rel];
        if ($out['key'] === '') {
            $sigParts[] = $rel . ':' . filemtime($real) . ':' . filesize($real);
        }
    }
    if ($out['key'] === '') {
        $out['key'] = 'walk:' . sha1(implode("\n", $sigParts));
    }
    return $out;
}

// ---------------------------------------------------------------- web pages

/** One conditional GET: ['status' => 200|304|0, 'body', 'type', 'etag', 'modified', 'error']. */
function http_get(Ctx $x, string $url, array $prev): array
{
    if (!function_exists('curl_init')) {
        return ['status' => 0, 'error' => 'this PHP has no curl extension; url sources need it'];
    }
    $max = $x->int('source_defaults.url_max_kb', 1) * 1024;
    $hdr = ['etag' => '', 'modified' => '', 'type' => ''];
    $body = '';
    $c = curl_init($url);
    $send = ['Accept: text/html, text/plain, text/markdown;q=0.9, */*;q=0.1'];
    if (($prev['etag'] ?? '') !== '') {
        $send[] = 'If-None-Match: ' . $prev['etag'];
    }
    if (($prev['modified'] ?? '') !== '') {
        $send[] = 'If-Modified-Since: ' . $prev['modified'];
    }
    curl_setopt_array($c, [
        CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
        CURLOPT_REDIR_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
        CURLOPT_FOLLOWLOCATION => true, CURLOPT_MAXREDIRS => 3,
        CURLOPT_CONNECTTIMEOUT => 5, CURLOPT_TIMEOUT => $x->int('source_defaults.url_timeout_seconds', 1),
        CURLOPT_USERAGENT => 'memory5 (Kombinat; personal index)', CURLOPT_HTTPHEADER => $send, CURLOPT_ENCODING => '',
        CURLOPT_HEADERFUNCTION => static function ($c, string $h) use (&$hdr): int {
            if (preg_match('/^(etag|last-modified|content-type):\s*(.+?)\s*$/i', $h, $m)) {
                $hdr[['etag' => 'etag', 'last-modified' => 'modified', 'content-type' => 'type'][strtolower($m[1])]] = $m[2];
            }
            return strlen($h);
        },
        CURLOPT_WRITEFUNCTION => static function ($c, string $d) use (&$body, $max): int {
            $body .= $d;
            return strlen($body) > $max ? 0 : strlen($d);
        },
    ]);
    $ok = curl_exec($c);
    $code = (int) curl_getinfo($c, CURLINFO_RESPONSE_CODE);
    $err = $ok === false ? (strlen($body) > $max ? 'larger than source_defaults.url_max_kb' : curl_error($c)) : '';
    curl_close($c);
    if ($err !== '') {
        return ['status' => 0, 'error' => $err];
    }
    return ['status' => $code, 'body' => $body, 'type' => strtolower($hdr['type']), 'etag' => $hdr['etag'], 'modified' => $hdr['modified'], 'error' => ''];
}

/** HTML to plain text with Markdown-like headings, plus the title and the page's same-host links. */
function html_text(string $html, string $base): array
{
    $doc = new \DOMDocument();
    @$doc->loadHTML('<?xml encoding="utf-8"?>' . $html, LIBXML_NONET | LIBXML_NOERROR | LIBXML_NOWARNING);
    $title = trim((string) ($doc->getElementsByTagName('title')->item(0)?->textContent ?? ''));
    $links = [];
    $host = strtolower((string) parse_url($base, PHP_URL_HOST));
    foreach (iterator_to_array($doc->getElementsByTagName('a')) as $a) {
        $u = resolve_url($base, (string) $a->getAttribute('href'));
        if ($u !== null && strtolower((string) parse_url($u, PHP_URL_HOST)) === $host
            && !preg_match('/\.(?:png|jpe?g|gif|svg|webp|ico|pdf|zip|gz|xz|tar|mp[34]|webm|exe|dmg|iso)$/i', (string) parse_url($u, PHP_URL_PATH))) {
            $links[$u] = true;
        }
    }
    foreach (['script', 'style', 'noscript', 'template', 'svg', 'iframe', 'head'] as $tag) {
        foreach (iterator_to_array($doc->getElementsByTagName($tag)) as $n) {
            $n->parentNode?->removeChild($n);
        }
    }
    foreach (['h1' => '# ', 'h2' => '## ', 'h3' => '### ', 'h4' => '#### '] as $tag => $mark) {
        foreach (iterator_to_array($doc->getElementsByTagName($tag)) as $n) {
            $n->insertBefore($doc->createTextNode("\n\n$mark"), $n->firstChild);
            $n->appendChild($doc->createTextNode("\n"));
        }
    }
    foreach (['p', 'li', 'tr', 'pre', 'div', 'section', 'article', 'br', 'blockquote'] as $tag) {
        foreach (iterator_to_array($doc->getElementsByTagName($tag)) as $n) {
            $n->appendChild($doc->createTextNode("\n"));
        }
    }
    $text = (string) ($doc->getElementsByTagName('body')->item(0)?->textContent ?? $doc->textContent);
    $text = preg_replace("/[ \t\r\f\v]+/u", ' ', $text) ?? '';
    $text = preg_replace("/ ?\n ?/", "\n", $text) ?? '';
    $text = trim(preg_replace("/\n{3,}/", "\n\n", $text) ?? '');
    return [$title, $text, array_keys($links)];
}

function resolve_url(string $base, string $href): ?string
{
    $href = trim($href);
    if ($href === '' || $href[0] === '#' || preg_match('/^(?:mailto|javascript|tel|data):/i', $href)) {
        return null;
    }
    $b = parse_url($base);
    if (preg_match('#^https?://#i', $href)) {
        $u = $href;
    } elseif (str_starts_with($href, '//')) {
        $u = ($b['scheme'] ?? 'https') . ':' . $href;
    } else {
        $origin = $b['scheme'] . '://' . $b['host'] . (isset($b['port']) ? ':' . $b['port'] : '');
        $path = $href[0] === '/' ? $href : preg_replace('#/[^/]*$#', '/', $b['path'] ?? '/') . $href;
        $u = $origin . clean_path(explode('?', $path, 2)[0]) . (str_contains($path, '?') ? '?' . explode('?', $path, 2)[1] : '');
    }
    $u = explode('#', $u, 2)[0];
    return strlen($u) <= 1024 ? $u : null;
}

// ---------------------------------------------------------------- the scan

function state_row(\PDO $db, string $id): array
{
    $s = $db->prepare('SELECT * FROM source_state WHERE id = ?');
    $s->execute([$id]);
    return $s->fetch(\PDO::FETCH_ASSOC) ?: ['id' => $id, 'sig' => '', 'cursor' => '', 'pass_started_at' => '', 'last_complete_at' => '',
        'next_due_at' => '', 'status' => 'new', 'last_error' => '', 'stats' => '{}'];
}

function state_put(\PDO $db, array $st): void
{
    $db->prepare('INSERT OR REPLACE INTO source_state (id, sig, cursor, pass_started_at, last_complete_at, next_due_at, status, last_error, stats)
        VALUES (:id, :sig, :cursor, :pass_started_at, :last_complete_at, :next_due_at, :status, :last_error, :stats)')
        ->execute(array_intersect_key($st, array_flip(['id', 'sig', 'cursor', 'pass_started_at', 'last_complete_at', 'next_due_at', 'status', 'last_error', 'stats'])));
}

function key_get(\PDO $db, string $src, string $path): string
{
    $s = $db->prepare('SELECT key FROM source_keys WHERE source = ? AND path = ?');
    $s->execute([$src, $path]);
    return (string) ($s->fetchColumn() ?: '');
}

function key_put(\PDO $db, string $src, string $path, string $key): void
{
    $db->prepare('INSERT OR REPLACE INTO source_keys (source, path, key) VALUES (?, ?, ?)')->execute([$src, $path, $key]);
}

/** Marks every doc of $src under $dir as seen in this pass (an unchanged project keeps its docs). */
function seen_under(\PDO $db, string $src, string $dir): void
{
    if ($dir === '') {
        return;
    }
    $p = rtrim($dir, '/') . '/';
    $db->prepare('INSERT OR IGNORE INTO scan_seen (source, ref) SELECT origin, ref FROM docs WHERE origin = :o AND substr(ref, 1, :n) = :p')
        ->execute([':o' => $src, ':n' => strlen($p), ':p' => $p]);
}

function seen(\PDO $db, string $src, string $ref): void
{
    $db->prepare('INSERT OR IGNORE INTO scan_seen (source, ref) VALUES (?, ?)')->execute([$src, $ref]);
}

/** Drops every doc a source owns, and its state: for removed or disabled sources. */
function drop_source_docs(\PDO $db, string $src): int
{
    $s = $db->prepare('SELECT source, ref FROM docs WHERE origin = ?');
    $s->execute([$src]);
    $n = 0;
    foreach ($s->fetchAll(\PDO::FETCH_NUM) as [$kind, $ref]) {
        $n += drop_doc($db, $kind, $ref) ? 1 : 0;
    }
    if ($n > 0) {
        // Files it held may sit in other sources' projects too: their next pass lists every project again.
        $db->exec('DELETE FROM source_keys');
    }
    $db->prepare('DELETE FROM source_keys WHERE source = ?')->execute([$src]);
    $db->prepare('DELETE FROM scan_seen WHERE source = ?')->execute([$src]);
    $db->prepare('DELETE FROM source_state WHERE id = ?')->execute([$src]);
    return $n;
}

/**
 * Scans the due sources within the budget: a source in the middle of a pass goes first, then the
 * most overdue. Fills $rep['sources'] with one line per source touched.
 */
function scan_sources(Ctx $x, callable $over, array &$rep): void
{
    $db = $x->db();
    $sources = all_sources($x);
    $now = time();
    // Docs of sources that no longer exist (or are off) leave the index.
    foreach ($db->query("SELECT DISTINCT origin FROM docs WHERE origin <> ''")->fetchAll(\PDO::FETCH_COLUMN) as $o) {
        if (!isset($sources[$o]) || !$sources[$o]['enabled']) {
            $rep['removed'] += drop_source_docs($db, (string) $o);
        }
    }
    foreach ($db->query('SELECT id FROM source_state')->fetchAll(\PDO::FETCH_COLUMN) as $o) {
        if (!isset($sources[$o])) {
            drop_source_docs($db, (string) $o);
        }
    }
    $queue = [];
    foreach ($sources as $id => $s) {
        if (!$s['enabled']) {
            continue;
        }
        $st = state_row($db, $id);
        $sig = source_sig($x, $s);
        $due = $st['cursor'] !== '' || $st['sig'] !== $sig || $st['next_due_at'] === '' || strtotime($st['next_due_at']) <= $now;
        if ($due) {
            $queue[] = [$st['cursor'] !== '' ? 0 : 1, $st['next_due_at'], $id, $sig, $st];
        }
    }
    sort($queue);
    foreach ($queue as [, , $id, $sig, $st]) {
        if ($over()) {
            $rep['status'] = 'partial';
            return;
        }
        $line = scan_one($x, $sources[$id], $sig, $st, $over, $rep);
        $rep['sources'][] = $line;
        if (!str_starts_with($line['status'], 'complete')) {
            $rep['status'] = 'partial';
            return;
        }
    }
}

/** One source's pass (or the rest of it). */
function scan_one(Ctx $x, array $s, string $sig, array $st, callable $over, array &$rep): array
{
    $db = $x->db();
    $id = $s['id'];
    $r = source_rules($x, $s);
    if ($st['sig'] !== $sig || $st['cursor'] === '') {
        $db->prepare('DELETE FROM scan_seen WHERE source = ?')->execute([$id]);
        $st = array_merge($st, ['sig' => $sig, 'cursor' => json_encode(['after' => '', 'f' => 0, 'queue' => [], 'done' => []]), 'pass_started_at' => now_utc(),
            'stats' => json_encode(['units' => 0, 'unchanged_units' => 0, 'files' => 0, 'indexed' => 0, 'pages' => 0, 'not_modified' => 0, 'shared' => 0])]);
    }
    $cur = json_decode($st['cursor'], true) ?: ['after' => '', 'f' => 0, 'queue' => [], 'done' => []];
    $stats = json_decode($st['stats'], true) ?: [];
    $notes = [];
    $finished = false;
    $error = '';
    if ($s['kind'] === 'url') {
        $finished = scan_url($x, $s, $r, $cur, $stats, $over, $rep, $error);
    } else {
        $units = $s['kind'] === 'path' ? path_units($x, $s, $r, $notes) : keyword_units($x, $s, $r, $notes);
        $finished = true;
        // Resume after the last finished unit by its label, so folders added or removed meanwhile shift nothing.
        $startAt = 0;
        if (($cur['after'] ?? '') !== '') {
            $pos = array_search($cur['after'], array_column($units, 'label'), true);
            $startAt = $pos === false ? 0 : $pos + 1;
            if ($pos === false) {
                $cur['f'] = 0;
            }
        }
        for ($i = $startAt; $i < count($units); $i++) {
            if ($over()) {
                $finished = false;
                break;
            }
            $u = $units[$i];
            $key = key_get($db, $id, $u['label']);
            $k = unit_files($x, $u, $r, true);
            if (!isset($u['only']) && !isset($u['depth']) && str_starts_with($k['key'], 'git:') && $key === $k['key'] . ':' . $sig) {
                seen_under($db, $id, (string) realpath($u['dir']));
                $stats['unchanged_units'] = ($stats['unchanged_units'] ?? 0) + 1;
                $cur['after'] = $u['label'];
                $cur['f'] = 0;
                continue;
            }
            $f = unit_files($x, $u, $r);
            if ($f['error'] !== '') {
                $notes[] = "{$u['label']}: {$f['error']}";
            }
            $complete = true;
            // A pass cut by the budget resumes at the file it stopped at (the list is sorted, the earlier ones are seen).
            $from = (int) ($cur['f'] ?? 0);
            foreach (array_slice($f['files'], $from) as $n => [$real, $title]) {
                if (($stats['files'] ?? 0) >= $r['max_total_files']) {
                    $notes[] = 'stopped at max_total_files';
                    $cur['f'] = 0;
                    break 2;
                }
                if ($over()) {
                    $complete = false;
                    $cur['f'] = $from + $n;
                    break;
                }
                $res = index_one($x, 'file', $real, $title, $id, $sig, $rep);
                seen($db, $id, $real);
                $stats['files'] = ($stats['files'] ?? 0) + 1;
                $stats[$res] = ($stats[$res] ?? 0) + 1;
            }
            if (!$complete) {
                $finished = false;
                break;
            }
            $cur['f'] = 0;
            $stats['units'] = ($stats['units'] ?? 0) + 1;
            if ($f['error'] === '') {
                key_put($db, $id, $u['label'], $f['key'] . ':' . $sig);
            }
            $cur['after'] = $u['label'];
        }
    }
    $st['stats'] = json_encode($stats);
    $st['last_error'] = $error !== '' ? $error : implode('; ', array_slice($notes, 0, 5));
    if ($finished) {
        // The pass saw everything it covers now: what it did not see leaves the index.
        $s2 = $db->prepare('SELECT source, ref FROM docs WHERE origin = ? AND ref NOT IN (SELECT ref FROM scan_seen WHERE source = ?)');
        $s2->execute([$id, $id]);
        foreach ($s2->fetchAll(\PDO::FETCH_NUM) as [$kind, $ref]) {
            $rep['removed'] += drop_doc($db, $kind, $ref) ? 1 : 0;
        }
        $db->prepare('DELETE FROM scan_seen WHERE source = ?')->execute([$id]);
        $st['cursor'] = '';
        $st['status'] = 'complete';
        $st['last_complete_at'] = now_utc();
        $st['next_due_at'] = gmdate('Y-m-d\TH:i:s\Z', time() + $r['every_seconds']);
    } else {
        $st['cursor'] = json_encode($cur);
        $st['status'] = 'partial';
    }
    state_put($db, $st);
    return ['id' => $id, 'status' => $st['status'], 'stats' => $stats, 'note' => $st['last_error']];
}

/** A url source: the start page, then same-host links up to `follow` levels and `max_pages` pages. */
function scan_url(Ctx $x, array $s, array $r, array &$cur, array &$stats, callable $over, array &$rep, string &$error): bool
{
    $db = $x->db();
    $id = $s['id'];
    if (($cur['queue'] ?? []) === [] && ($cur['done'] ?? []) === []) {
        $cur['queue'] = [[$s['target'], 0]];
    }
    while (($cur['queue'] ?? []) !== []) {
        if ($over()) {
            return false;
        }
        if (count($cur['done']) >= $r['max_pages']) {
            break;
        }
        [$url, $depth] = array_shift($cur['queue']);
        if (in_array($url, $cur['done'], true)) {
            continue;
        }
        $cur['done'][] = $url;
        $prev = json_decode(key_get($db, $id, $url), true) ?: [];
        $have = $db->prepare("SELECT 1 FROM docs WHERE source = 'url' AND ref = ?");
        $have->execute([$url]);
        $exists = (bool) $have->fetchColumn();
        $res = http_get($x, $url, $exists && ($prev['sig'] ?? '') === source_sig($x, $s) ? $prev : []);
        $links = $prev['links'] ?? [];
        if ($res['status'] === 304 && $exists) {
            $stats['not_modified'] = ($stats['not_modified'] ?? 0) + 1;
            seen($db, $id, $url);
        } elseif ($res['status'] === 200) {
            $type = $res['type'];
            if (str_contains($type, 'html') || $type === '') {
                [$title, $text, $links] = html_text($res['body'], $url);
            } elseif (str_starts_with($type, 'text/')) {
                [$title, $text, $links] = ['', $res['body'], []];
            } else {
                $error = "$url: content type $type is not text";
                continue;
            }
            if (!is_text($text) || trim($text) === '') {
                $error = "$url: no text";
                continue;
            }
            [$text, $n] = $x->redact($text);
            $rep['redactions'] += $n;
            $title = $title !== '' ? clean($title, true) : $url;
            $rep['chunks'] += put_doc($x, 'url', $url, uhead($title, 200), sha1($text) . ':' . source_sig($x, $s), $text, $id);
            seen($db, $id, $url);
            $stats['pages'] = ($stats['pages'] ?? 0) + 1;
            key_put($db, $id, $url, json_encode(['etag' => $res['etag'], 'modified' => $res['modified'], 'links' => array_slice($links, 0, 200),
                'sig' => source_sig($x, $s)]));
        } else {
            $error = "$url: " . ($res['error'] !== '' ? $res['error'] : 'HTTP ' . $res['status']);
            if ($exists) {
                seen($db, $id, $url); // a page that fails once keeps its old text until it answers again
            }
            continue;
        }
        if ($depth < $r['follow']) {
            foreach ($links as $l) {
                if (!in_array($l, $cur['done'], true)) {
                    $cur['queue'][] = [$l, $depth + 1];
                }
            }
        }
    }
    return true;
}

// ---------------------------------------------------------------- the editor

function op_source_list(Ctx $x): array
{
    $db = $x->db();
    $all = all_sources($x);
    $counts = $db->query("SELECT origin, COUNT(*) FROM docs WHERE origin <> '' GROUP BY origin")->fetchAll(\PDO::FETCH_KEY_PAIR);
    $out = [];
    foreach ($all as $id => $s) {
        $st = state_row($db, $id);
        $r = source_rules($x, $s);
        $out[] = ['id' => $id, 'origin' => $s['origin'], 'kind' => $s['kind'], 'target' => $s['target'], 'about' => $s['about'],
            'enabled' => $s['enabled'], 'every' => $r['every'], 'preset' => $r['preset'], 'mode' => $r['mode'], 'rules' => $s['rules'],
            'docs' => (int) ($counts[$id] ?? 0), 'status' => $st['status'], 'last_complete_at' => $st['last_complete_at'],
            'next_due_at' => $st['next_due_at'], 'note' => $st['last_error'], 'stats' => json_decode($st['stats'], true) ?: (object) []];
    }
    // Editor rows the current rules refuse stay visible, so the human can fix or remove them.
    foreach ($db->query('SELECT id, kind, target, about FROM sources ORDER BY id')->fetchAll(\PDO::FETCH_ASSOC) as $row) {
        if (!isset($all[$row['id']])) {
            $out[] = ['id' => $row['id'], 'origin' => 'editor', 'kind' => $row['kind'], 'target' => $row['target'], 'about' => $row['about'],
                'enabled' => false, 'status' => 'invalid', 'note' => 'refused by the current rules or shadowed by a config source', 'docs' => 0];
        }
    }
    return ['sources' => $out];
}

function op_source_show(Ctx $x, string $id): array
{
    foreach (op_source_list($x)['sources'] as $s) {
        if ($s['id'] === $id) {
            $all = all_sources($x);
            $s['effective_rules'] = isset($all[$id]) ? source_rules($x, $all[$id]) : null;
            return $s;
        }
    }
    fail("no source $id", 3);
}

/** Adds (or with $edit, changes) one editor source; only the given fields change on edit. */
function op_source_put(Ctx $x, array $in, bool $edit): array
{
    require_human($x, $edit ? 'source edit' : 'source add');
    $db = $x->db();
    $id = (string) ($in['id'] ?? '');
    $all = all_sources($x);
    if (isset($all[$id]) && $all[$id]['origin'] !== 'editor') {
        fail("source $id comes from the " . $all[$id]['origin'] . ' layer; change it there', 4);
    }
    $s = $db->prepare('SELECT * FROM sources WHERE id = ?');
    $s->execute([$id]);
    $row = $s->fetch(\PDO::FETCH_ASSOC) ?: null;
    if ($edit && $row === null) {
        fail("no editor source $id", 3);
    }
    if (!$edit && $row !== null) {
        fail("source $id exists; use source edit", 4);
    }
    $rules = $row !== null ? (json_decode((string) $row['rules'], true) ?: []) : [];
    foreach ($in['rules'] ?? [] as $k => $v) {
        if ($v === null) {
            unset($rules[$k]);
        } else {
            $rules[$k] = $v;
        }
    }
    $def = ['id' => $id, 'kind' => $in['kind'] ?? $row['kind'] ?? '', 'target' => $in['target'] ?? $row['target'] ?? '',
        'about' => $in['about'] ?? $row['about'] ?? '', 'rules' => $rules,
        'enabled' => $in['enabled'] ?? (isset($row['enabled']) ? (bool) $row['enabled'] : true)];
    $n = source_norm($x, $def, 'editor');
    if ($n['kind'] === 'path' && ($why = denied_root(expand_home($n['target']))) !== null) {
        fail("source $id: $why", 7);
    }
    $actor = (string) (getenv('KOMBINAT_ACTOR') ?: 'cli');
    $db->prepare('INSERT OR REPLACE INTO sources (id, kind, target, about, rules, enabled, created_at, updated_at, updated_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)')->execute([$n['id'], $n['kind'], $n['target'], $n['about'],
        json_encode((object) $n['rules'], JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE), $n['enabled'] ? 1 : 0,
        $row['created_at'] ?? now_utc(), now_utc(), $actor]);
    emit($edit ? 'source.changed' : 'source.added', "source/$id", sprintf('%s source %s (%s)', $edit ? 'Changed' : 'Added', $id, $n['kind']),
        ['source' => $id, 'kind' => $n['kind'], 'enabled' => $n['enabled'], 'by' => $actor]);
    return op_source_show($x, $id);
}

function op_source_remove(Ctx $x, string $id): array
{
    require_human($x, 'source remove');
    $db = $x->db();
    $s = $db->prepare('DELETE FROM sources WHERE id = ?');
    $s->execute([$id]);
    if ($s->rowCount() === 0) {
        $all = all_sources($x);
        fail(isset($all[$id]) ? "source $id comes from the {$all[$id]['origin']} layer; change it there" : "no editor source $id", isset($all[$id]) ? 4 : 3);
    }
    $db->beginTransaction();
    $n = isset(all_sources($x)[$id]) ? 0 : drop_source_docs($db, $id);
    $db->commit();
    emit('source.removed', "source/$id", "Removed source $id and $n documents", ['source' => $id, 'docs' => $n]);
    return ['id' => $id, 'removed_docs' => $n];
}

/** Makes a source due now (and with $full forgets its change keys, so every unit is listed again). */
function op_source_rescan(Ctx $x, string $id, bool $full): array
{
    require_human($x, 'source rescan');
    if (!isset(all_sources($x)[$id])) {
        fail("no source $id", 3);
    }
    $db = $x->db();
    $db->prepare("UPDATE source_state SET next_due_at = '' WHERE id = ?")->execute([$id]);
    if ($full) {
        $db->prepare('DELETE FROM source_keys WHERE source = ?')->execute([$id]);
    }
    return ['id' => $id, 'due' => 'now', 'full' => $full];
}

/** A dry run: what a pass of the source would cover now. Nothing is read beyond names, sizes and git state. */
function op_source_test(Ctx $x, string $id, int $seconds): array
{
    $all = all_sources($x);
    if (!isset($all[$id])) {
        fail("no source $id", 3);
    }
    $s = $all[$id];
    $r = source_rules($x, $s);
    $sig = source_sig($x, $s);
    $db = $x->db();
    $start = microtime(true);
    $notes = [];
    $out = ['id' => $id, 'kind' => $s['kind'], 'rules' => $r, 'units' => 0, 'unchanged_units' => 0, 'files' => 0, 'bytes' => 0,
        'skipped' => 0, 'capped' => 0, 'est_chunks' => 0, 'complete' => true, 'sample' => [], 'notes' => []];
    if ($s['kind'] === 'url') {
        $out['notes'][] = 'a url source fetches up to ' . $r['max_pages'] . ' pages (follow ' . $r['follow'] . '); the test fetches nothing';
        return $out;
    }
    $units = $s['kind'] === 'path' ? path_units($x, $s, $r, $notes) : keyword_units($x, $s, $r, $notes);
    $chunk = $x->int('index.chunk_bytes', 64);
    foreach ($units as $u) {
        if (microtime(true) - $start > $seconds) {
            $out['complete'] = false;
            $notes[] = "stopped after $seconds s";
            break;
        }
        $out['units']++;
        $k = unit_files($x, $u, $r, true);
        if (!isset($u['only']) && !isset($u['depth']) && str_starts_with($k['key'], 'git:') && key_get($db, $id, $u['label']) === $k['key'] . ':' . $sig) {
            $out['unchanged_units']++;
            continue;
        }
        $f = unit_files($x, $u, $r);
        $out['skipped'] += $f['skipped'];
        $out['capped'] += $f['capped'];
        foreach ($f['files'] as [$real, $title]) {
            $b = (int) filesize($real);
            $out['files']++;
            $out['bytes'] += $b;
            $out['est_chunks'] += max(1, (int) ceil($b / $chunk));
            if (count($out['sample']) < 15) {
                $out['sample'][] = $real;
            }
        }
        if ($f['error'] !== '') {
            $notes[] = "{$u['label']}: {$f['error']}";
        }
    }
    $out['notes'] = array_merge($out['notes'], array_slice($notes, 0, 20));
    return $out;
}
