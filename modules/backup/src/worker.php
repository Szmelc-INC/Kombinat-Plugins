<?php
// Backup worker entrypoint (grant worker): while kombinat serve runs it makes
// the daily copy, also one that was missed while the computer was off, and the
// copies `now` asks for.
declare(strict_types=1);

namespace Kombinat\Backup;

require __DIR__ . '/backup.php';

strict();

const LOOK_SECONDS = 2;
const DUE_SECONDS = 60;

function log_line(string $text): void
{
    fwrite(STDERR, stamp() . " $text\n");
}

try {
    $cfg = config();
    root();
    $lock = hold('worker.lock') ?? fail('conflict', 'another worker of this module runs already');
    ftruncate($lock, 0);
    fwrite($lock, fingerprint($cfg));
    fflush($lock);
} catch (Failure $e) {
    log_line($e->getMessage());
    exit(EXIT_CODES[$e->kind]);
}
$next = 0;
while (true) {
    clearstatcache();
    try {
        answer($cfg);
        if (time() >= $next) {
            $next = time() + DUE_SECONDS;
            if (due($cfg, time())) {
                run($cfg, 'daily');
            }
        }
    } catch (Failure $e) {
        log_line($e->getMessage()); // the event is written already
    } catch (\Throwable $e) {
        log_line('unexpected error in ' . basename($e->getFile()) . ':' . $e->getLine());
        $next = time() + DUE_SECONDS;
    }
    sleep(LOOK_SECONDS);
}
