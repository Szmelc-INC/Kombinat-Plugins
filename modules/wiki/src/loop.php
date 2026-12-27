<?php
// Wiki on a schedule: `tick` sends one pack at a time to one agent through the dispatcher and stores the
// answers through the same checks as `put`. All state is KOMBINAT_DATA/run.json, saved before and after every
// step, so a run that dies continues where it stopped. Answers are data: they only ever reach accept().
declare(strict_types=1);

namespace Wiki;

// How long a send without an outcome is left alone: longer than any run of the core may live by default.
const SEND_SETTLE_SECONDS = 60;
// How many recent dispatches and jobs are searched for a send that never reported back.
const LOOKUP_LIMIT = 100;
// CallError code of an answer longer than the core passes on (1 MiB).
const CUT = -2;
// A model Ollama runs in its cloud: listed by the local server, but not on this machine.
const CLOUD_MODEL_RE = '/[:-]cloud$/i';

/** Another module's failed run (code = its exit code) or a failed bus call (code = -1, or CUT). */
final class CallError extends \RuntimeException
{
}

/** Runs another module's cli with --json over the module bus (DECISIONS.md 35): [exit code, stdout, stderr]. */
function bus_run(string $module, array $args, string $stdin = ''): array
{
    $sock = getenv('KOMBINAT_BUS');
    if ($sock === false || $sock === '') {
        throw new CallError('no module bus: run through kombinat with the grants (config/core.toml: modules.grants = ["wiki:*"])', -1);
    }
    $body = json_encode(['entrypoint' => 'cli', 'args' => ['--json', ...$args], 'stdin' => $stdin], JSON_OUT | JSON_INVALID_UTF8_SUBSTITUTE);
    $s = @stream_socket_client("unix://$sock", $errno, $errstr, 5);
    if ($s === false) {
        throw new CallError("module bus: $errstr", -1);
    }
    stream_set_timeout($s, 60);
    // HTTP/1.0: the answer ends where the connection does, never chunked.
    $req = "POST /modules/$module/run HTTP/1.0\r\nHost: bus\r\nContent-Type: application/json\r\nContent-Length: " . strlen($body) . "\r\n\r\n$body";
    for ($sent = 0; $sent < strlen($req); $sent += $n) {
        $n = @fwrite($s, substr($req, $sent, 65536));
        if ($n === false || $n === 0) {
            throw new CallError('module bus: the connection broke', -1);
        }
    }
    $raw = (string) stream_get_contents($s);
    fclose($s);
    $doc = json_decode(explode("\r\n\r\n", $raw, 2)[1] ?? '', true);
    if (!is_array($doc)) {
        throw new CallError("module bus: no answer from $module", -1);
    }
    $r = $doc['data'] ?? null;
    if (($doc['ok'] ?? false) !== true || !is_array($r)) {
        throw new CallError('module bus: ' . one_line((string) ($doc['error'] ?? 'bad answer')), -1);
    }
    $code = (int) ($r['exit_code'] ?? -1);
    if (($r['truncated'] ?? false) === true) {
        $code = CUT;
    } elseif ($code === 0 && ($r['error'] ?? '') !== '') {
        $code = -1;
    }
    return [$code, (string) ($r['stdout'] ?? ''), (string) (($r['stderr'] ?? '') ?: ($r['error'] ?? ''))];
}

/** Like bus_run, but a failed run throws and the JSON answer comes back decoded. */
function call(string $module, array $args, string $stdin = ''): array
{
    [$code, $out, $err] = bus_run($module, $args, $stdin);
    if ($code !== 0) {
        throw new CallError("$module exited $code: " . one_line($err), $code);
    }
    $v = json_decode($out, true);
    if (!is_array($v)) {
        throw new CallError("$module: bad JSON answer", -1);
    }
    return $v;
}

/** Another module's message as one short printable line. */
function one_line(string $s): string
{
    $s = mb_scrub($s, 'UTF-8');
    return mb_strcut(trim((string) preg_replace('/[\p{Cc}\s]+/u', ' ', $s)), 0, 300, 'UTF-8');
}

// ---------------------------------------------------------------- state

function run_file(): string
{
    return data_dir() . '/run.json';
}

function load_run(): array
{
    $empty = ['round_at' => 0, 'round' => null, 'job' => null, 'failed' => [], 'last' => null];
    $t = @file_get_contents(run_file());
    if ($t === false) {
        return $empty;
    }
    $v = json_decode($t, true);
    if (!is_array($v)) {
        fail('run.json is damaged; move it away to start a new round');
    }
    return $v + $empty;
}

function save_run(array $st): void
{
    write_atomic(run_file(), json_encode($st, JSON_OUT | JSON_PRETTY_PRINT) . "\n");
}

// ---------------------------------------------------------------- gates

/** Whether HH:MM lies in the window; from = to is always, from after to wraps over midnight. */
function in_window(string $now, string $from, string $to): bool
{
    if ($from === $to) {
        return true;
    }
    return $from < $to ? $now >= $from && $now < $to : $now >= $from || $now < $to;
}

/**
 * The agent the next pack goes to: [name, ''] or ['', why not]. It is always one named agent, so the
 * dispatcher never moves a pack elsewhere. The dispatcher's catalog says where an agent's prompts go; "free"
 * means a service that may train on them.
 */
function choose_agent(array $cfg): array
{
    $want = $cfg['run']['agent'];
    $args = ['pick', '--role', 'summarize', '--needs', 'none'];
    if ($want !== '') {
        array_push($args, '--agent', $want);
    } else {
        $local = [];
        $other = [];
        foreach (call($cfg['modules']['fleet'], ['agents', '--all'])['agents'] ?? [] as $a) {
            $ok = ($a['kind'] ?? '') === 'local' && ($a['found'] ?? false) === true && !preg_match(CLOUD_MODEL_RE, (string) ($a['model'] ?? ''));
            $ok ? $local[] = (string) $a['name'] : $other[] = (string) ($a['name'] ?? '');
        }
        if ($local === []) {
            return ['', 'the fleet has no local model that can run here: add one, or name an agent in run.agent'];
        }
        if ($other !== []) {
            array_push($args, '--exclude', implode(',', $other));
        }
    }
    [$code, $out, $err] = bus_run($cfg['modules']['dispatcher'], $args);
    $doc = json_decode($out, true);
    if (($code !== 0 && $code !== 4) || !is_array($doc)) {
        throw new CallError("{$cfg['modules']['dispatcher']} exited $code: " . one_line($err), $code);
    }
    $name = $want !== '' ? $want : (string) ($doc['pick']['agent'] ?? '');
    $known = false;
    foreach ($doc['pick']['candidates'] ?? [] as $c) {
        if (($c['agent'] ?? '') !== $name) {
            continue;
        }
        $known = true;
        if (($c['where'] ?? '') !== 'local' && $want === '') {
            return ['', "$name does not run on this machine: name it in run.agent to use it"];
        }
        if (!in_array($c['where'] ?? '', ['local', 'cloud'], true) && !$cfg['run']['allow_sharing']) {
            return ['', "$name is a service that may share or train on prompts: run.allow_sharing is false"];
        }
    }
    if ($code !== 0 || !$known) {
        return ['', $want !== '' ? "the dispatcher cannot give work to $want now" : 'no local model can take work now'];
    }
    return [$name, ''];
}

// ---------------------------------------------------------------- one job

/**
 * Looks at the open job. Returns why the tick has to wait, or '' once the job is off the state: its answer
 * stored, refused, or its send found to have never happened.
 */
function follow(array $cfg, array &$st, array &$did): string
{
    $j = $st['job'];
    if ($j['dispatch'] === 0 && $j['job'] === 0) {
        // The run that sent it never wrote down the outcome. Look for the send by its unique title before
        // sending again; the worker may hold a job whose dispatch was never saved.
        if (time() - $j['sent_at'] < SEND_SETTLE_SECONDS) {
            return "the send of {$j['unit']} is settling";
        }
        foreach ([['dispatch', 'dispatcher', ['list', '--status', 'all'], 'module:wiki'],
            ['job', 'worker', ['list'], 'module:' . $cfg['modules']['dispatcher']]] as [$key, $mod, $args, $by]) {
            foreach (call($cfg['modules'][$mod], [...$args, '--limit', (string) LOOKUP_LIMIT]) as $row) {
                if (($row['title'] ?? '') === $j['title'] && ($row['requested_by'] ?? '') === $by) {
                    $j[$key] = (int) $row['id'];
                    break 2;
                }
            }
        }
        if ($j['dispatch'] === 0 && $j['job'] === 0) {
            // It costs a try: a pack the dispatcher always refuses must not hold up the round for ever.
            $st['job'] = null;
            $st['round']['tries']++;
            save_run($st);
            $did[] = "the send of {$j['unit']} never arrived";
            return '';
        }
        $st['job'] = $j;
        save_run($st);
    }
    $viaDispatcher = $j['dispatch'] > 0;
    try {
        $v = $viaDispatcher ? call($cfg['modules']['dispatcher'], ['show', (string) $j['dispatch']])
            : call($cfg['modules']['worker'], ['show', (string) $j['job']]);
    } catch (CallError $e) {
        if ($e->getCode() !== 3) {
            throw $e;
        }
        $v = ['state' => 'failed'];
    }
    if ($viaDispatcher) {
        $j['job'] = (int) ($v['job'] ?? 0);
    }
    $state = (string) ($v['state'] ?? '');
    if (in_array($state, ['queued', 'running', 'pending_approval'], true)) {
        $st['job'] = $j;
        save_run($st);
        return "{$j['agent']} has {$j['unit']}" . ($j['part'] > 0 ? " part {$j['part']}" : ' article') . " ($state)";
    }
    $problems = null;
    if ($state === 'done') {
        try {
            $a = call($cfg['modules']['worker'], ['output', (string) $j['job']]);
            $dir = units($cfg)[$j['unit']] ?? null;
            if ($dir === null) {
                give_up($st, 'the unit is no longer configured', $did);
                return '';
            }
            $problems = ($a['truncated'] ?? false) === true ? ['the answer was cut off: write a shorter one']
                : accept($cfg, $j['unit'], $dir, $j['part'], $j['agent'], (string) ($a['output'] ?? ''), $j['rev']);
        } catch (CallError $e) {
            if ($e->getCode() === CUT) {
                $problems = ['the answer is larger than 256 KiB'];
            } elseif ($e->getCode() !== 3) {
                throw $e;
            }
        }
    }
    if ($problems === []) {
        $did[] = 'stored ' . ($j['part'] > 0 ? "notes part {$j['part']} of" : 'the article of') . " {$j['unit']}";
        $st['job'] = null;
        $st['round']['problems'] = [];
        if ($j['part'] === 0) {
            $st['round']['written'][] = $j['unit'];
            unset($st['failed'][$j['unit']]);
            next_unit($st);
        }
        save_run($st);
        return '';
    }
    if ($state === 'cancelled') {
        give_up($st, 'its job was cancelled', $did);
        return '';
    }
    // Only this module's own words go to the state, the events and the next prompt, never the agent's.
    $st['job'] = null;
    $st['round']['tries']++;
    $st['round']['problems'] = $problems ?? [];
    save_run($st);
    emit('answer.refused', "unit/{$j['unit']}", $problems === null ? "the job for {$j['unit']} failed" : "refused an answer for {$j['unit']}", [
        'part' => $j['part'], 'agent' => $j['agent'], 'job' => $j['job'], 'try' => $st['round']['tries'],
        'reason' => $problems === null ? 'job failed' : 'not valid', 'problems' => count($problems ?? []),
    ]);
    $did[] = ($problems === null ? 'a failed job' : 'a refused answer') . " for {$j['unit']}, try {$st['round']['tries']} of {$cfg['run']['tries']}";
    return '';
}

// ---------------------------------------------------------------- the round

function next_unit(array &$st): void
{
    array_shift($st['round']['queue']);
    $st['round']['rev'] = '';
    $st['round']['tries'] = 0;
    $st['round']['problems'] = [];
}

/** Leaves the unit at the head of the queue for a later round. */
function give_up(array &$st, string $why, array &$did): void
{
    $unit = $st['round']['queue'][0];
    $st['job'] = null;
    $st['round']['failed'][] = $unit;
    $st['failed'][$unit] = time();
    next_unit($st);
    save_run($st);
    emit('unit.failed', "unit/$unit", "no article for $unit: $why", ['reason' => $why]);
    $did[] = "gave up $unit: $why";
}

/** Starts a round when one is due: the new and stale units, those that failed before last, oldest first. */
function start_round(array $cfg, array &$st, array &$did): bool
{
    $rows = unit_rows($cfg);
    $st['failed'] = array_intersect_key($st['failed'], array_flip(array_column($rows, 'unit')));
    $due = array_filter($rows, static fn ($r) => $r['state'] !== 'fresh' && $r['files'] > 0);
    usort($due, static fn ($a, $b) => [$st['failed'][$a['unit']] ?? 0, $a['unit']] <=> [$st['failed'][$b['unit']] ?? 0, $b['unit']]);
    $queue = array_slice(array_column($due, 'unit'), 0, $cfg['run']['units']);
    $st['round_at'] = time();
    if ($queue === []) {
        save_run($st);
        $did[] = 'no unit is new or stale';
        return false;
    }
    $st['round'] = ['at' => $st['round_at'], 'queue' => $queue, 'rev' => '', 'tries' => 0, 'problems' => [], 'written' => [], 'failed' => []];
    save_run($st);
    emit('round.started', 'wiki', 'a round over ' . count($queue) . ' of ' . count($due) . ' new or stale units', ['units' => $queue, 'due' => count($due)]);
    $did[] = 'started a round: ' . implode(', ', $queue);
    return true;
}

/** The next pack of the round: [unit, part (0 = the article), rev, text], or null when the round has none left. */
function next_pack(array $cfg, array &$st, array &$did): ?array
{
    while (($unit = $st['round']['queue'][0] ?? null) !== null) {
        $dir = units($cfg)[$unit] ?? null;
        if ($dir === null) {
            give_up($st, 'the unit is no longer configured', $did);
            continue;
        }
        $capped = 0;
        $files = walk($dir, $cfg, $capped);
        $rev = revision($dir, $files);
        if ($st['round']['rev'] === '') {
            $st['round']['rev'] = $rev;
        }
        if ((stored($cfg, $unit)[0]['source_rev'] ?? '') === $rev) {
            $did[] = "$unit is fresh already";
            next_unit($st);
            save_run($st);
            continue;
        }
        if ($st['round']['rev'] !== $rev) {
            give_up($st, 'it changed while its article was being written', $did);
            continue;
        }
        if ($st['round']['tries'] >= $cfg['run']['tries']) {
            give_up($st, 'no valid answer in ' . $st['round']['tries'] . ' tries', $did);
            continue;
        }
        $omitted = [];
        $n = count(parts($dir, $files, $cfg, $omitted));
        $part = 0;
        for ($k = 1; $n > 1 && $k <= $n; $k++) {
            if (!is_file(notes_dir($unit) . "/$k.md") || notes_rev($unit, $k) !== $rev) {
                $part = $k;
                break;
            }
        }
        $text = pack_text($cfg, $unit, $dir, max($part, 1), $part === 0 && $n > 1, false);
        if ($st['round']['problems'] !== []) {
            $text .= "\nYour previous answer was refused:\n- " . implode("\n- ", $st['round']['problems'])
                . "\nDo the task again, fix this, and print only the answer.\n";
        }
        return [$unit, $part, $rev, $text];
    }
    return null;
}

/** One pass: take in the open job, then send the next pack. Returns why nothing (more) was sent. */
function tick(array $cfg, array &$st, array &$did): string
{
    if (!$cfg['run']['on']) {
        return 'run.on is false: the wiki runs no agent';
    }
    if ($st['job'] !== null && ($why = follow($cfg, $st, $did)) !== '') {
        return $why;
    }
    $hour = trim((string) shell_exec('date +%H:%M'));
    if (!in_window($hour, $cfg['run']['from'], $cfg['run']['to'])) {
        return "$hour is outside {$cfg['run']['from']}-{$cfg['run']['to']}";
    }
    if ($st['round'] === null) {
        $next = $st['round_at'] + $cfg['run']['every_hours'] * 3600;
        if (time() < $next) {
            return 'the next round starts at ' . gmdate('Y-m-d\TH:i:s\Z', $next);
        }
        if (!start_round($cfg, $st, $did)) {
            return 'nothing to write';
        }
    }
    $pack = next_pack($cfg, $st, $did);
    if ($pack === null) {
        $r = $st['round'];
        $st['last'] = ['at' => $r['at'], 'finished' => time(), 'written' => $r['written'], 'failed' => $r['failed']];
        $st['round'] = null;
        save_run($st);
        emit('round.finished', 'wiki', count($r['written']) . ' articles written, ' . count($r['failed']) . ' units failed',
            ['written' => $r['written'], 'failed' => $r['failed']]);
        $did[] = 'finished the round: ' . count($r['written']) . ' written, ' . count($r['failed']) . ' failed';
        return 'the round is over';
    }
    [$unit, $part, $rev, $text] = $pack;
    [$agent, $why] = choose_agent($cfg);
    if ($agent === '') {
        save_run($st);
        return $why;
    }
    $what = $part > 0 ? "part $part" : 'article';
    $title = "wiki $unit $what " . bin2hex(random_bytes(6));
    $st['job'] = ['unit' => $unit, 'part' => $part, 'rev' => $rev, 'agent' => $agent, 'title' => $title, 'dispatch' => 0, 'job' => 0, 'sent_at' => time()];
    save_run($st);
    // Whatever goes wrong from here on, follow() finds out by the title whether the pack was queued.
    $v = call($cfg['modules']['dispatcher'], ['enqueue', $agent, '--stdin', '--title', $title, '--role', 'summarize', '--needs', 'none'], $text);
    $st['job']['dispatch'] = (int) ($v['id'] ?? 0);
    $st['job']['job'] = (int) ($v['job'] ?? 0);
    save_run($st);
    emit('pack.sent', "unit/$unit", "sent $unit $what to $agent",
        ['part' => $part, 'agent' => $agent, 'dispatch' => $st['job']['dispatch'], 'bytes' => strlen($text), 'try' => $st['round']['tries'] + 1]);
    $did[] = "sent $unit $what to $agent";
    return "$agent has the work";
}

function cmd_tick(array $cfg, array $args): void
{
    [$f, $pos] = flags($args, [], ['json']);
    if ($pos !== []) {
        fail('usage: tick [--json]', 2);
    }
    // A run by hand without the core has no actor and counts as the human.
    $actor = (string) getenv('KOMBINAT_ACTOR');
    if ($actor !== '' && !in_array($actor, [...$cfg['gates']['human_actors'], ...$cfg['gates']['tick_actors']], true)) {
        fail("tick is the human's or the core's schedule: $actor may not (gates.tick_actors)", 7);
    }
    ensure_dir(data_dir());
    $lock = @fopen(data_dir() . '/run.lock', 'c');
    if ($lock === false) {
        fail('cannot open run.lock');
    }
    $did = [];
    $err = null;
    if (!flock($lock, LOCK_EX | LOCK_NB)) {
        $why = 'another tick is running';
    } else {
        $st = load_run();
        try {
            $why = tick($cfg, $st, $did);
        } catch (CallError $e) {
            $err = $why = $e->getMessage();
        }
    }
    if (isset($f['json'])) {
        echo json_encode(['did' => $did, 'why' => $why], JSON_OUT), "\n";
    } else {
        echo implode("\n", [...$did, $why]), "\n";
    }
    if ($err !== null) {
        fail($err);
    }
}

/** What `status` says about the runs; asks no other module. */
function run_status(array $cfg): array
{
    $st = load_run();
    $r = $st['round'];
    $j = $st['job'];
    return [
        'on' => $cfg['run']['on'],
        'agent' => $cfg['run']['agent'],
        'round' => $r === null ? null : ['left' => $r['queue'], 'written' => $r['written'], 'failed' => $r['failed'], 'tries' => $r['tries']],
        'job' => $j === null ? null : ['unit' => $j['unit'], 'part' => $j['part'], 'agent' => $j['agent'], 'dispatch' => $j['dispatch'],
            'job' => $j['job'], 'sent_at' => gmdate('Y-m-d\TH:i:s\Z', $j['sent_at'])],
        'last' => $st['last'] === null ? null : ['finished' => gmdate('Y-m-d\TH:i:s\Z', $st['last']['finished']),
            'written' => $st['last']['written'], 'failed' => $st['last']['failed']],
    ];
}
