<?php
// Locales engine: reads packs, looks texts up, checks packs, writes drafts.
declare(strict_types=1);

namespace Locales;

final class UsageError extends \RuntimeException
{
}

final class RunError extends \RuntimeException
{
}

const LOCALE_RE = '/^[a-z]{2}(-[A-Z]{2})?$/D';
const MODULE_RE = '/^[a-z][a-z0-9]*(-[a-z0-9]+)*$/D';
const KEY_RE = '/^module\.([a-z][a-z0-9]*(?:-[a-z0-9]+)*)\.[A-Za-z0-9._-]+$/D';
const OUTPUT_MAX = 65536;

/** Mirror of config.default.toml for standalone runs. */
function defaults(): array
{
    return [
        'enabled' => false,
        'packs' => ['dir' => '..', 'max_bytes' => 1048576],
        'lookup' => ['default' => 'en', 'fallback' => 'en'],
        'draft' => ['command' => [], 'timeout_seconds' => 6, 'budget_seconds' => 20],
    ];
}

function config(): array
{
    $cfg = defaults();
    $raw = getenv('KOMBINAT_CONFIG');
    if ($raw !== false && $raw !== '') {
        $over = json_decode($raw, true);
        if (!is_array($over)) {
            throw new RunError('KOMBINAT_CONFIG is not a JSON object');
        }
        foreach ($over as $k => $v) {
            if (isset($cfg[$k]) && is_array($cfg[$k])) {
                $v = is_array($v) ? array_replace($cfg[$k], $v) : throw new RunError("config $k: must be a table");
            }
            $cfg[$k] = $v;
        }
    }
    foreach (['default', 'fallback'] as $k) {
        if (!is_string($cfg['lookup'][$k]) || !preg_match(LOCALE_RE, $cfg['lookup'][$k])) {
            throw new RunError("config lookup.$k: not a locale code");
        }
    }
    $range = [['packs', 'max_bytes', 16777216], ['draft', 'timeout_seconds', 600], ['draft', 'budget_seconds', 3600]];
    foreach ($range as [$t, $k, $max]) {
        $v = $cfg[$t][$k];
        if (!is_int($v) || $v < 1 || $v > $max) {
            throw new RunError("config $t.$k: must be 1 to $max");
        }
    }
    $cmd = $cfg['draft']['command'];
    if (!is_array($cmd) || !array_is_list($cmd) || array_filter($cmd, static fn($a) => !is_string($a)) !== []) {
        throw new RunError('config draft.command: must be an array of strings');
    }
    if (!is_string($cfg['packs']['dir']) || $cfg['packs']['dir'] === '') {
        throw new RunError('config packs.dir: must be a directory');
    }
    return $cfg;
}

function need_locale(string $locale): string
{
    if (!preg_match(LOCALE_RE, $locale)) {
        throw new UsageError('not a locale code (want xx or xx-XX)');
    }
    return $locale;
}

function need_module(array $cfg, string $module): string
{
    if (!preg_match(MODULE_RE, $module)) {
        throw new UsageError('not a module name');
    }
    if (!in_array($module, modules($cfg), true)) {
        throw new RunError("no module with packs: $module");
    }
    return $module;
}

function packs_dir(array $cfg): string
{
    $dir = $cfg['packs']['dir'];
    return $dir[0] === '/' ? $dir : dirname(__DIR__) . '/' . $dir;
}

/** @return list<string> modules that have a locales directory */
function modules(array $cfg): array
{
    $names = @scandir(packs_dir($cfg));
    if ($names === false) {
        throw new RunError('packs.dir cannot be read: ' . $cfg['packs']['dir']);
    }
    return array_values(array_filter($names, static fn($n) => preg_match(MODULE_RE, $n)
        && is_dir(packs_dir($cfg) . "/$n/locales")));
}

/** @return list<string> locales one module ships */
function module_locales(array $cfg, string $module): array
{
    $out = [];
    foreach (@scandir(packs_dir($cfg) . "/$module/locales") ?: [] as $file) {
        $locale = substr($file, 0, -5);
        if (str_ends_with($file, '.json') && preg_match(LOCALE_RE, $locale)) {
            $out[] = $locale;
        }
    }
    return $out;
}

/** One pack as key => text, or a string that says why it cannot be used. */
function read_pack(array $cfg, string $module, string $locale): array|string
{
    $file = packs_dir($cfg) . "/$module/locales/$locale.json";
    if (!is_file($file)) {
        return 'missing';
    }
    if (filesize($file) > $cfg['packs']['max_bytes']) {
        return 'larger than packs.max_bytes';
    }
    $raw = @file_get_contents($file);
    if ($raw === false) {
        return 'cannot be read';
    }
    $obj = json_decode($raw);
    if (!$obj instanceof \stdClass) {
        return 'not a JSON object';
    }
    $pack = get_object_vars($obj);
    foreach ($pack as $key => $text) {
        if (!is_string($text)) {
            return "key $key is not a string";
        }
    }
    return $pack;
}

/** @return list<string> sorted unique placeholder names */
function placeholders(string $text): array
{
    preg_match_all('/\{([A-Za-z][A-Za-z0-9_]*)\}/', $text, $m);
    $names = array_values(array_unique($m[1]));
    sort($names);
    return $names;
}

/** @param array<string,string> $vars */
function get(array $cfg, string $key, ?string $locale, array $vars): array
{
    $locale = need_locale($locale ?? $cfg['lookup']['default']);
    if (!preg_match(KEY_RE, $key, $m)) {
        throw new UsageError('key must look like module.NAME.KEY');
    }
    $text = null;
    $from = null;
    // The region falls back to its language before the fallback locale.
    foreach (array_unique([$locale, substr($locale, 0, 2), $cfg['lookup']['fallback']]) as $try) {
        $pack = read_pack($cfg, $m[1], $try);
        if (is_array($pack) && isset($pack[$key]) && $pack[$key] !== '') {
            [$text, $from] = [$pack[$key], $try];
            break;
        }
    }
    // One pass, so a value that looks like a placeholder is never expanded again.
    $map = [];
    foreach ($vars as $name => $value) {
        $map['{' . $name . '}'] = $value;
    }
    return ['key' => $key, 'locale' => $locale, 'from' => $from, 'found' => $text !== null,
        'text' => $text === null ? $key : strtr($text, $map)];
}

/** Every text of one module in one locale, with gaps filled from the fallback. */
function pack(array $cfg, string $module, ?string $locale): array
{
    need_module($cfg, $module);
    $locale = need_locale($locale ?? $cfg['lookup']['default']);
    $texts = [];
    foreach (array_unique([$cfg['lookup']['fallback'], substr($locale, 0, 2), $locale]) as $try) {
        $pack = read_pack($cfg, $module, $try);
        if (is_array($pack)) {
            $texts = array_replace($texts, array_filter($pack, static fn($t) => $t !== ''));
        }
    }
    return ['module' => $module, 'locale' => $locale, 'texts' => (object) $texts];
}

function list_packs(array $cfg): array
{
    $out = [];
    foreach (modules($cfg) as $module) {
        foreach (module_locales($cfg, $module) as $locale) {
            $pack = read_pack($cfg, $module, $locale);
            $out[] = ['module' => $module, 'locale' => $locale,
                'keys' => is_array($pack) ? count($pack) : 0, 'problem' => is_array($pack) ? '' : $pack];
        }
    }
    return $out;
}

function check(array $cfg, ?string $only): array
{
    $source = $cfg['lookup']['fallback'];
    $problems = [];
    $packs = 0;
    $add = static function (string $m, string $l, string $key, string $msg) use (&$problems): void {
        $problems[] = ['module' => $m, 'locale' => $l, 'key' => $key, 'problem' => $msg];
    };
    foreach ($only === null ? modules($cfg) : [need_module($cfg, $only)] as $module) {
        $base = read_pack($cfg, $module, $source);
        foreach (array_unique([$source, ...module_locales($cfg, $module)]) as $locale) {
            $packs++;
            $pack = $locale === $source ? $base : read_pack($cfg, $module, $locale);
            if (!is_array($pack)) {
                $add($module, $locale, '', $pack);
                continue;
            }
            foreach ($pack as $key => $text) {
                if (!preg_match(KEY_RE, (string) $key, $m) || $m[1] !== $module) {
                    $add($module, $locale, (string) $key, "key is outside module.$module.*");
                }
                if (trim($text) === '') {
                    $add($module, $locale, (string) $key, 'empty text');
                }
            }
            if ($locale === $source || !is_array($base)) {
                continue;
            }
            foreach (array_keys(array_diff_key($base, $pack)) as $key) {
                $add($module, $locale, (string) $key, 'missing key');
            }
            foreach (array_keys(array_diff_key($pack, $base)) as $key) {
                $add($module, $locale, (string) $key, "key is not in $source");
            }
            foreach (array_intersect_key($pack, $base) as $key => $text) {
                if (placeholders($text) !== placeholders($base[$key])) {
                    $add($module, $locale, (string) $key, "placeholders differ from $source");
                }
            }
        }
    }
    return ['ok' => $problems === [], 'packs' => $packs, 'problems' => $problems];
}

/** Runs the translator on one text; null when it failed, timed out or broke a placeholder. */
function translate(array $cfg, string $text, string $source, string $target): ?string
{
    $argv = array_map(
        static fn($a) => strtr($a, ['{source}' => $source, '{target}' => $target]),
        $cfg['draft']['command'],
    );
    // Files instead of pipes: a translator that fills a pipe can never block the run.
    $in = tmpfile();
    $out = tmpfile();
    if ($in === false || $out === false) {
        throw new RunError('cannot create a temporary file');
    }
    fwrite($in, $text);
    rewind($in);
    $proc = @proc_open($argv, [0 => $in, 1 => $out, 2 => ['file', '/dev/null', 'w']], $pipes);
    if (!is_resource($proc)) {
        throw new RunError('the translator cannot be started: ' . $argv[0]);
    }
    $end = microtime(true) + $cfg['draft']['timeout_seconds'];
    while (($st = proc_get_status($proc))['running']) {
        if (microtime(true) >= $end || fstat($out)['size'] > OUTPUT_MAX) {
            proc_terminate($proc, 9);
            proc_close($proc);
            return null;
        }
        usleep(20000);
    }
    proc_close($proc);
    rewind($out);
    $got = trim((string) stream_get_contents($out, OUTPUT_MAX));
    if ($st['exitcode'] !== 0 || $got === '' || preg_match('//u', $got) !== 1
        || placeholders($got) !== placeholders($text)) {
        return null;
    }
    return $got;
}

/**
 * Drafts the texts a pack lacks into KOMBINAT_DATA/drafts/MODULE/LOCALE.json.
 * The module source tree is never written; a human reviews and commits a draft.
 */
function draft(array $cfg, string $module, string $locale): array
{
    need_module($cfg, $module);
    need_locale($locale);
    $source = $cfg['lookup']['fallback'];
    if ($locale === $source) {
        throw new UsageError("$locale is the source language");
    }
    if ($cfg['draft']['command'] === []) {
        throw new RunError('drafts are off: set draft.command');
    }
    $data = getenv('KOMBINAT_DATA');
    if ($data === false || $data === '' || $data[0] !== '/') {
        throw new RunError('KOMBINAT_DATA must be an absolute directory');
    }
    $base = read_pack($cfg, $module, $source);
    if (!is_array($base)) {
        throw new RunError("source pack $module/$source: $base");
    }
    $have = read_pack($cfg, $module, $locale);
    if (is_string($have) && $have !== 'missing') {
        throw new RunError("pack $module/$locale: $have");
    }
    $have = is_array($have) ? $have : [];
    $dir = "$data/drafts/$module";
    if (!is_dir($dir) && !@mkdir($dir, 0700, true) && !is_dir($dir)) {
        throw new RunError('the draft directory cannot be created');
    }
    $lock = fopen("$dir/$locale.lock", 'c');
    if ($lock === false || !flock($lock, LOCK_EX | LOCK_NB)) {
        throw new RunError('another draft run holds this pack');
    }
    $file = "$dir/$locale.json";
    $old = is_file($file) ? json_decode((string) file_get_contents($file), true) : [];
    $old = is_array($old) ? array_filter($old, is_string(...)) : [];
    $end = microtime(true) + $cfg['draft']['budget_seconds'];
    $new = [];
    $n = ['translated' => 0, 'failed' => 0, 'pending' => 0];
    foreach ($base as $key => $text) {
        $known = ($have[$key] ?? '') !== '' ? $have[$key] : ($old[$key] ?? '');
        // An older draft is reused only while its placeholders still fit the source text.
        if ($known !== '' && placeholders($known) === placeholders($text)) {
            $new[$key] = $known;
        } elseif (microtime(true) >= $end) {
            $n['pending']++;
        } elseif (($got = translate($cfg, $text, $source, $locale)) !== null) {
            $new[$key] = $got;
            $n['translated']++;
        } else {
            $n['failed']++;
        }
    }
    $flags = JSON_PRETTY_PRINT | JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES | JSON_THROW_ON_ERROR;
    $json = json_encode((object) $new, $flags);
    if (@file_put_contents("$file.tmp", $json . "\n") === false || !rename("$file.tmp", $file)) {
        throw new RunError('the draft cannot be written');
    }
    $counts = ['module' => $module, 'locale' => $locale, 'keys' => count($base)] + $n;
    emit(
        'locales.drafted',
        "$module/$locale",
        "draft $module/$locale: {$n['translated']} translated, {$n['failed']} failed, {$n['pending']} pending",
        $counts,
    );
    return $counts + ['file' => $file];
}

function emit(string $action, string $subject, string $summary, array $payload): void
{
    $file = getenv('KOMBINAT_EVENTS');
    if ($file === false || $file === '') {
        return;
    }
    file_put_contents($file, to_json(compact('action', 'subject', 'summary', 'payload')) . "\n", FILE_APPEND);
}

function to_json(mixed $v): string
{
    return json_encode(
        $v,
        JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES | JSON_INVALID_UTF8_SUBSTITUTE | JSON_THROW_ON_ERROR,
    );
}
