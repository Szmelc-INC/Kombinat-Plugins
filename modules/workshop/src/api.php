<?php
// Workshop api entrypoint: reads one JSON request on stdin, for example {"op":"catalog"}, and
// answers one JSON document on stdout: {"ok":true,"op":"catalog","data":{...}} or
// {"ok":false,"op":"catalog","error":{"code":"...","message":"..."}}. The exit code follows
// the error code (MODULE.md). It takes no arguments.
// Inside the mesh: POST /api/modules/workshop/run {"entrypoint":"api","stdin":"..."}.
// Standalone: KOMBINAT_DATA=DIR php -f src/api.php < request.json
declare(strict_types=1);

namespace Kombinat\Workshop;

require __DIR__ . '/workshop.php';

strict();

function api_main(array $argv): int
{
    $raw = stream_get_contents(STDIN);
    $req = null;
    $problem = null;
    if (count($argv) > 1) {
        $problem = 'the api entrypoint takes no arguments; send the request as JSON on stdin';
    } elseif (!is_string($raw) || trim($raw) === '') {
        $problem = 'the api entrypoint reads one JSON request on stdin, for example {"op":"catalog"}';
    } else {
        try {
            $req = json_decode($raw, false, 16, JSON_THROW_ON_ERROR);
        } catch (\JsonException $e) {
            $problem = 'the request is not JSON: ' . $e->getMessage();
        }
        if ($problem === null && !$req instanceof \stdClass) {
            $problem = 'the request must be a JSON object';
        }
    }
    if ($problem !== null) {
        $doc = ['ok' => false, 'op' => null, 'error' => ['code' => 'invalid', 'message' => $problem]];
        $code = EXIT_CODES['invalid'];
    } else {
        [$doc, $code] = respond(get_object_vars($req));
    }
    fwrite(STDOUT, json_encode($doc, JSON_FLAGS | JSON_INVALID_UTF8_SUBSTITUTE) . "\n");
    return $code;
}

exit(api_main($argv));
