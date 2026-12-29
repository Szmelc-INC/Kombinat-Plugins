<?php
// Backup api entrypoint: reads one JSON request on stdin, for example
// {"op":"status"}, and answers one JSON document on stdout (MODULE.md).
declare(strict_types=1);

namespace Kombinat\Backup;

require __DIR__ . '/backup.php';

strict();

$req = json_decode((string) stream_get_contents(STDIN), true, 16);
[$doc, $code] = is_array($req) && !array_is_list($req)
    ? respond($req)
    : [['ok' => false, 'op' => null, 'error' => ['code' => 'invalid', 'message' => 'the api entrypoint reads one JSON request on stdin, for example {"op":"status"}']], EXIT_CODES['invalid']];
fwrite(STDOUT, json_encode($doc, JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE) . "\n");
exit($code);
