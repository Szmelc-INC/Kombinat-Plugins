<?php
// Locales API entrypoint: one JSON object on stdin, one JSON answer on stdout.
// Exit codes: 0 done, 1 runtime error, 2 invalid request.
declare(strict_types=1);

namespace Locales;

require __DIR__ . '/locales.php';

/** op => field => whether it is required */
const FIELDS = [
    'get' => ['key' => true, 'locale' => false, 'vars' => false],
    'pack' => ['module' => true, 'locale' => false],
    'list' => [],
    'check' => ['module' => false],
    'draft' => ['module' => true, 'locale' => true],
];

function handle(string $raw): mixed
{
    $req = json_decode($raw, true);
    if (!is_array($req) || ($req !== [] && array_is_list($req))) {
        throw new UsageError('the request must be one JSON object');
    }
    $op = $req['op'] ?? null;
    if (!is_string($op) || !isset(FIELDS[$op])) {
        throw new UsageError('op must be one of ' . implode(', ', array_keys(FIELDS)));
    }
    unset($req['op']);
    foreach ($req as $k => $v) {
        if (!isset(FIELDS[$op][$k])) {
            throw new UsageError("$op: unknown field");
        }
        if ($k === 'vars' ? !is_array($v) : !is_string($v)) {
            throw new UsageError("$op: $k has the wrong type");
        }
    }
    foreach (FIELDS[$op] as $k => $required) {
        if ($required && !isset($req[$k])) {
            throw new UsageError("$op: $k is required");
        }
    }
    $vars = [];
    foreach ($req['vars'] ?? [] as $name => $value) {
        if (!preg_match('/^[A-Za-z][A-Za-z0-9_]*$/D', (string) $name) || (!is_string($value) && !is_int($value))) {
            throw new UsageError('get: vars must map names to strings or integers');
        }
        $vars[$name] = (string) $value;
    }
    $cfg = config();
    return match ($op) {
        'get' => get($cfg, $req['key'], $req['locale'] ?? null, $vars),
        'pack' => pack($cfg, $req['module'], $req['locale'] ?? null),
        'list' => list_packs($cfg),
        'check' => check($cfg, $req['module'] ?? null),
        'draft' => draft($cfg, $req['module'], $req['locale']),
    };
}

try {
    echo to_json(['ok' => true, 'data' => handle((string) stream_get_contents(STDIN))]), "\n";
} catch (UsageError $e) {
    echo to_json(['ok' => false, 'error' => $e->getMessage()]), "\n";
    exit(2);
} catch (\Throwable $e) {
    echo to_json(['ok' => false, 'error' => $e->getMessage()]), "\n";
    exit(1);
}
