<?php
// Locales CLI entrypoint.
// Mesh:       kombinat module run locales -- COMMAND [flags] [args]
// Standalone: php -f modules/locales/src/cli.php -- COMMAND [flags] [args]
// Exit codes: 0 done, 1 runtime error or failed check, 2 usage error.
declare(strict_types=1);

namespace Locales;

require __DIR__ . '/locales.php';

const USAGE = <<<'TXT'
    locales — one lookup over every module's language packs.

    Usage: cli.php COMMAND [flags] [args]
      get KEY [--locale L] [--json] [NAME=VALUE...]   print one text
      pack MODULE [--locale L]                        print a module's texts as JSON
      list [--json]                                   list every pack
      check [MODULE] [--json]                         check keys, placeholders and empty texts
      draft MODULE LOCALE [--json]                    machine-draft missing texts (never into the source tree)
      help                                            this text

    TXT;

/** A text of this module itself, always from its own pack. */
function own(array $cfg, string $key, array $vars): string
{
    $cfg['packs']['dir'] = '..';
    return get($cfg, "module.locales.$key", null, array_map(strval(...), $vars))['text'];
}

function main(array $args): int
{
    $json = false;
    $locale = null;
    $pos = [];
    for ($i = 0; $i < count($args); $i++) {
        $a = $args[$i];
        if ($a === '--json') {
            $json = true;
        } elseif ($a === '--locale') {
            $locale = $args[++$i] ?? throw new UsageError('--locale needs a value');
        } elseif (str_starts_with($a, '--locale=')) {
            $locale = substr($a, 9);
        } elseif (str_starts_with($a, '-') && !in_array($a, ['-h', '--help'], true)) {
            throw new UsageError("unknown flag: $a");
        } else {
            $pos[] = $a;
        }
    }
    $cmd = array_shift($pos) ?? 'help';
    $count = static function (int $min, int $max) use ($pos, $cmd): void {
        if (count($pos) < $min || count($pos) > $max) {
            throw new UsageError("$cmd: wrong number of arguments");
        }
    };
    if (in_array($cmd, ['help', '-h', '--help'], true)) {
        echo USAGE;
        return 0;
    }
    if ($locale !== null && !in_array($cmd, ['get', 'pack'], true)) {
        throw new UsageError("$cmd takes no --locale");
    }
    $cfg = config();
    switch ($cmd) {
        case 'get':
            $count(1, PHP_INT_MAX);
            $vars = [];
            foreach (array_slice($pos, 1) as $pair) {
                if (!preg_match('/^([A-Za-z][A-Za-z0-9_]*)=(.*)$/Ds', $pair, $m)) {
                    throw new UsageError('variables look like NAME=VALUE');
                }
                $vars[$m[1]] = $m[2];
            }
            $r = get($cfg, $pos[0], $locale, $vars);
            echo $json ? to_json($r) : $r['text'], "\n";
            return $r['found'] ? 0 : 1;
        case 'pack':
            $count(1, 1);
            echo to_json(pack($cfg, $pos[0], $locale)), "\n";
            return 0;
        case 'list':
            $count(0, 0);
            $rows = list_packs($cfg);
            if ($json) {
                echo to_json($rows), "\n";
                return 0;
            }
            printf("%-24s %-6s %5s  %s\n", 'MODULE', 'LOCALE', 'KEYS', 'PROBLEM');
            foreach ($rows as $r) {
                echo rtrim(sprintf('%-24s %-6s %5d  %s', $r['module'], $r['locale'], $r['keys'], $r['problem'])), "\n";
            }
            return 0;
        case 'check':
            $count(0, 1);
            $r = check($cfg, $pos[0] ?? null);
            if ($json) {
                echo to_json($r), "\n";
                return $r['ok'] ? 0 : 1;
            }
            foreach ($r['problems'] as $p) {
                echo rtrim("{$p['module']}/{$p['locale']} {$p['key']}"), ": {$p['problem']}\n";
            }
            echo own($cfg, $r['ok'] ? 'check.ok' : 'check.failed',
                ['packs' => $r['packs'], 'count' => count($r['problems'])]), "\n";
            return $r['ok'] ? 0 : 1;
        case 'draft':
            $count(2, 2);
            $r = draft($cfg, $pos[0], $pos[1]);
            echo $json ? to_json($r) : own($cfg, 'draft.done', $r) . "\n" . $r['file'], "\n";
            return $r['failed'] === 0 ? 0 : 1;
    }
    throw new UsageError("unknown command: $cmd");
}

try {
    exit(main(array_slice($argv, 1)));
} catch (UsageError $e) {
    fwrite(STDERR, 'locales: ' . $e->getMessage() . "\n" . USAGE);
    exit(2);
} catch (\Throwable $e) {
    fwrite(STDERR, 'locales: ' . $e->getMessage() . "\n");
    exit(1);
}
