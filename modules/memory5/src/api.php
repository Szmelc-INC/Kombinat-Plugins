<?php
// Memory 5 API entrypoint: reads one JSON request on stdin, answers one JSON document on stdout.
// Mesh: POST /api/modules/memory5/run {"entrypoint":"api","stdin":"{\"action\":\"query\",\"q\":\"...\"}"}
//       or: kombinat module run --entrypoint api --stdin memory5 < request.json
// Answer: {"ok":true,"data":{...}} or {"ok":false,"error":"..."}; exit 0, 1 (runtime) or 2 (bad request).
declare(strict_types=1);

namespace Memory5;

require __DIR__ . '/engine.php';

/** Actions this entrypoint answers; each maps to the same operation the CLI runs. */
const ACTIONS = ['query', 'status', 'index', 'memory.add', 'memory.list', 'memory.delete', 'journal.add', 'journal.list',
    'source.list', 'source.show', 'source.add', 'source.edit', 'source.remove', 'source.rescan', 'source.test'];

function field(array $req, string $key, string $type, mixed $default = null): mixed
{
    if (!array_key_exists($key, $req)) {
        if ($default === null) {
            fail("field \"$key\" is required", 2);
        }
        return $default;
    }
    $v = $req[$key];
    $ok = match ($type) {
        'string' => is_string($v),
        'int' => is_int($v) && $v > 0,
        'bool' => is_bool($v),
    };
    if (!$ok) {
        fail("field \"$key\" must be " . ($type === 'int' ? 'a positive integer' : "a $type"), 2);
    }
    return $v;
}

function handle(array $req): array
{
    $action = $req['action'] ?? null;
    if (!is_string($action) || !in_array($action, ACTIONS, true)) {
        fail('field "action" must be one of: ' . implode(', ', ACTIONS), 2);
    }
    $allowed = match ($action) {
        'query' => ['q', 'limit', 'source'],
        'index' => ['rebuild'],
        'memory.add', 'journal.add' => ['text'],
        'memory.list' => ['limit'],
        'memory.delete' => ['id'],
        'journal.list' => ['day', 'limit'],
        'source.show', 'source.remove' => ['id'],
        'source.add', 'source.edit' => ['id', 'kind', 'target', 'about', 'rules', 'enabled'],
        'source.rescan' => ['id', 'full'],
        'source.test' => ['id', 'seconds'],
        default => [],
    };
    foreach (array_keys($req) as $k) {
        if ($k !== 'action' && !in_array($k, $allowed, true)) {
            fail("unknown field \"$k\" for action $action", 2);
        }
    }
    $x = new Ctx();
    return match ($action) {
        'query' => op_query($x, field($req, 'q', 'string'), array_key_exists('limit', $req) ? field($req, 'limit', 'int') : null,
            field($req, 'source', 'string', '')),
        'status' => op_status($x),
        'index' => op_index($x, field($req, 'rebuild', 'bool', false)),
        'memory.add' => op_memory_add($x, field($req, 'text', 'string')),
        'memory.list' => op_memory_list($x, field($req, 'limit', 'int', 50)),
        'memory.delete' => op_memory_delete($x, field($req, 'id', 'int')),
        'journal.add' => op_journal_add($x, field($req, 'text', 'string')),
        'journal.list' => op_journal_list($x, field($req, 'day', 'string', ''), field($req, 'limit', 'int', 50)),
        'source.list' => op_source_list($x),
        'source.show' => op_source_show($x, field($req, 'id', 'string')),
        'source.add', 'source.edit' => op_source_put($x, source_req($req), $action === 'source.edit'),
        'source.remove' => op_source_remove($x, field($req, 'id', 'string')),
        'source.rescan' => op_source_rescan($x, field($req, 'id', 'string'), field($req, 'full', 'bool', false)),
        'source.test' => op_source_test($x, field($req, 'id', 'string'), min(25, field($req, 'seconds', 'int', 20))),
    };
}

/** A source.add/edit request: rules is an object whose null values fall back to the defaults. */
function source_req(array $req): array
{
    $in = ['id' => field($req, 'id', 'string'), 'rules' => []];
    foreach (['kind', 'target', 'about'] as $k) {
        if (array_key_exists($k, $req)) {
            $in[$k] = field($req, $k, 'string');
        }
    }
    if (array_key_exists('enabled', $req)) {
        $in['enabled'] = field($req, 'enabled', 'bool');
    }
    if (array_key_exists('rules', $req)) {
        if (!is_array($req['rules']) || (array_is_list($req['rules']) && $req['rules'] !== [])) {
            fail('field "rules" must be an object', 2);
        }
        $in['rules'] = $req['rules'];
    }
    return $in;
}

strict_errors();
try {
    $raw = (string) stream_get_contents(STDIN);
    $req = json_decode($raw, true);
    if (!is_array($req) || array_is_list($req) && $req !== []) {
        fail('stdin must hold one JSON object, e.g. {"action":"query","q":"..."}', 2);
    }
    echo json_out(['ok' => true, 'data' => handle($req)]);
    exit(0);
} catch (Fail $e) {
    echo json_out(['ok' => false, 'error' => $e->getMessage()]);
    exit($e->getCode() ?: 1);
} catch (\Throwable $e) {
    echo json_out(['ok' => false, 'error' => 'internal error: ' . $e->getMessage()]);
    exit(1);
}
