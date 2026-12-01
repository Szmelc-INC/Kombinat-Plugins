<?php
// Workshop remote: the local bare clone of the plugins repository and the GitHub calls a
// contribution needs. Git and gh run without a shell; hooks, filters and checkouts are never
// used, so nothing from the repository can run here. No call in this module merges anything.
declare(strict_types=1);

namespace Kombinat\Workshop;

const BASE_REF = 'refs/workshop/base';
const PR_REF = 'refs/workshop/pr';
const BRANCH_RE = '#^plugin/([a-z][a-z0-9-]*)-\d{14}$#D';

function repo_url(): string
{
    $r = config()['repo'];
    return $r['url'] ?: "https://github.com/{$r['slug']}.git";
}

// git runs one command on the bare clone. $token reaches github.com only, and only through
// the environment, never through arguments.
function git(array $args, string $stdin = '', array $env = [], string $token = '', bool $check = true): string
{
    $env += [
        'GIT_DIR' => data_dir() . '/repo.git', 'GIT_CONFIG_NOSYSTEM' => '1', 'GIT_CONFIG_GLOBAL' => '/dev/null',
        'GIT_TERMINAL_PROMPT' => '0', 'GIT_ASKPASS' => '/bin/false', 'GIT_ALLOW_PROTOCOL' => 'https:file',
    ];
    $conf = [['core.hooksPath', '/dev/null'], ['gc.auto', '0'], ['fetch.fsckObjects', 'true']];
    if ($token !== '') {
        $conf[] = ['http.https://github.com/.extraheader', 'Authorization: Basic ' . base64_encode("x-access-token:$token")];
        $conf[] = ['http.followRedirects', 'false'];
    }
    $env['GIT_CONFIG_COUNT'] = (string) count($conf);
    foreach ($conf as $i => [$k, $v]) {
        $env["GIT_CONFIG_KEY_$i"] = $k;
        $env["GIT_CONFIG_VALUE_$i"] = $v;
    }
    [$code, $out, $err] = run([config()['tools']['git'], ...$args], $env, $stdin);
    if ($code !== 0 && $check) {
        fail('remote', "git {$args[0]}: " . substr(trim($err) ?: "exit $code", 0, 600));
    }
    return $code === 0 ? $out : '';
}

function cloned(): bool
{
    return is_dir(data_dir() . '/repo.git/objects');
}

// refresh fetches the newest state of the plugins repository and answers its commit.
function refresh(): string
{
    if (!cloned()) {
        git(['init', '--quiet', '--bare']);
    }
    git(['fetch', '--quiet', '--no-tags', '--no-write-fetch-head', repo_url(), '+refs/heads/' . config()['repo']['branch'] . ':' . BASE_REF]);
    touch(data_dir() . '/refreshed');
    return base();
}

// base is the fetched commit; the first call fetches.
function base(): string
{
    $id = cloned() ? trim(git(['rev-parse', '--verify', '--quiet', BASE_REF . '^{commit}'], check: false)) : '';
    return $id !== '' ? $id : refresh();
}

// catalog lists every plugin of a commit: [name => [path => [mode, blob id, size]]].
function catalog(string $commit): array
{
    $dir = config()['repo']['dir'];
    $out = [];
    foreach (explode("\0", git(['ls-tree', '-r', '-z', '--long', $commit, "$dir/"])) as $line) {
        if (preg_match('#^(\d{6}) \w+ ([0-9a-f]{40,64}) +(\d+|-)\t[^/]+/([^/]+)/(.+)$#Ds', $line, $m) && preg_match(NAME_RE, $m[4])) {
            $out[$m[4]][$m[5]] = [$m[1], $m[2], (int) $m[3]];
        }
    }
    ksort($out, SORT_STRING);
    return $out;
}

// tree_problem says why a plugin of the repository cannot be taken; '' means it can.
function tree_problem(array $tree): string
{
    $lim = config()['limits'];
    if (count($tree) > $lim['plugin_max_files'] || array_sum(array_column($tree, 2)) > $lim['plugin_max_bytes']) {
        return 'the plugin goes over the limits (limits.*)';
    }
    foreach ($tree as $path => [$mode, , $size]) {
        if ($mode !== '100644' && $mode !== '100755') {
            return "$path is not a plain file";
        }
        if ($size > $lim['file_max_bytes']) {
            return "$path goes over limits.file_max_bytes";
        }
        $why = path_problem((string) $path);
        if ($why !== '') {
            return "$path $why";
        }
    }
    return '';
}

// blobs reads many objects with one git process: [id => bytes].
function blobs(array $ids): array
{
    $ids = array_values(array_unique($ids));
    if (!$ids) {
        return [];
    }
    $raw = git(['cat-file', '--batch'], implode("\n", $ids) . "\n");
    $out = [];
    $at = 0;
    foreach ($ids as $id) {
        $nl = strpos($raw, "\n", $at);
        if ($nl === false || !preg_match('/^[0-9a-f]+ blob (\d+)$/D', substr($raw, $at, $nl - $at), $m)) {
            fail('remote', "git has no blob $id");
        }
        $out[$id] = substr($raw, $nl + 1, (int) $m[1]);
        $at = $nl + 2 + (int) $m[1];
    }
    return $out;
}

// take reads the file set of one plugin out of the clone.
function take(array $tree): array
{
    $why = tree_problem($tree);
    if ($why !== '') {
        fail('invalid', $why);
    }
    $data = blobs(array_column($tree, 1));
    $files = [];
    foreach ($tree as $path => [$mode, $id]) {
        $files[(string) $path] = ['data' => $data[$id], 'x' => $mode === '100755'];
    }
    ksort($files, SORT_STRING);
    return $files;
}

// store_tree writes $commit's tree with one plugin replaced by $files and answers the tree id.
function store_tree(string $commit, string $name, array $files): string
{
    $env = ['GIT_INDEX_FILE' => stage() . '/index', 'GIT_WORK_TREE' => stage()]; // update-index wants a work tree; it stays empty
    $dir = config()['repo']['dir'];
    git(['read-tree', $commit], env: $env);
    $old = git(['ls-files', '-z', '--', "$dir/$name/"], env: $env);
    if ($old !== '') {
        git(['update-index', '-z', '--force-remove', '--stdin'], $old, $env);
    }
    // --stdin-paths hashes every file with one process; --no-filters keeps the bytes as they are.
    $tmp = stage();
    $paths = [];
    foreach (array_values($files) as $n => $f) {
        file_put_contents("$tmp/$n", $f['data']);
        $paths[] = "$tmp/$n";
    }
    git(['hash-object', '-w', '--no-filters', '--stdin-paths'], implode("\n", $paths) . "\n");
    $info = '';
    foreach (ids($files) as $path => [$mode, $id]) {
        $info .= "$mode $id\t$dir/$name/$path\0";
    }
    git(['update-index', '-z', '--index-info'], $info, $env);
    return trim(git(['write-tree'], env: $env));
}

// ---- GitHub ----------------------------------------------------------------

function gh_env(): array
{
    $t = config()['tools'];
    $env = ['GH_PROMPT_DISABLED' => '1', 'GH_NO_UPDATE_NOTIFIER' => '1', 'NO_COLOR' => '1'];
    if ($t['token_file'] !== '') {
        $tok = is_readable($t['token_file']) ? trim((string) file_get_contents($t['token_file'])) : '';
        if (!preg_match('/^[A-Za-z0-9_]{20,255}$/D', $tok)) {
            fail('config', 'tools.token_file holds no GitHub token');
        }
        $env['GH_TOKEN'] = $tok;
    } elseif ($t['find_session'] && function_exists('posix_getuid')) {
        // The core passes no session variables (issue 20); gh may keep its login in the keyring.
        $dir = '/run/user/' . posix_getuid();
        if (is_dir($dir)) {
            $env += ['XDG_RUNTIME_DIR' => $dir, 'DBUS_SESSION_BUS_ADDRESS' => "unix:path=$dir/bus"];
        }
    }
    return $env;
}

// gh_api sends one GitHub API call and answers the decoded body.
function gh_api(string $method, string $path, ?array $body = null): array
{
    $argv = [config()['tools']['gh'], 'api', '--hostname', 'github.com', '-X', $method, $path];
    if ($body !== null) {
        array_push($argv, '--input', '-');
    }
    [$code, $out, $err] = run($argv, gh_env(), $body === null ? '' : json_encode($body, JSON_FLAGS));
    if ($code !== 0) {
        fail('remote', "GitHub $method $path: " . substr(trim($err) ?: "exit $code", 0, 500));
    }
    $v = json_decode($out, true, 128);
    if (!is_array($v)) {
        fail('remote', "GitHub $method $path: the answer is not JSON");
    }
    return $v;
}

function gh_token(): string
{
    $env = gh_env();
    if (isset($env['GH_TOKEN'])) {
        return $env['GH_TOKEN'];
    }
    [$code, $out] = run([config()['tools']['gh'], 'auth', 'token', '--hostname', 'github.com'], $env);
    if ($code !== 0 || trim($out) === '') {
        fail('config', 'gh is not logged in: run gh auth login, or set tools.token_file');
    }
    return trim($out);
}

// me is the GitHub user the workshop acts for.
function me(): array
{
    $u = gh_api('GET', 'user');
    $login = $u['login'] ?? null;
    if (!is_int($u['id'] ?? null) || !is_string($login) || !preg_match('/^[A-Za-z0-9-]{1,39}$/D', $login)) {
        fail('remote', 'GitHub names no user');
    }
    return ['id' => $u['id'], 'login' => $login];
}

// my_pulls lists the pull requests the workshop opened for this user, newest first.
function my_pulls(array $me, string $state): array
{
    $slug = config()['repo']['slug'];
    $out = [];
    for ($page = 1; $page <= 5; $page++) {
        $got = gh_api('GET', "repos/$slug/pulls?state=$state&per_page=100&page=$page");
        foreach ($got as $p) {
            $ref = (string) ($p['head']['ref'] ?? '');
            if (($p['user']['id'] ?? null) === $me['id'] && preg_match(BRANCH_RE, $ref, $m)) {
                $out[] = [
                    'plugin' => $m[1], 'number' => (int) $p['number'], 'title' => (string) $p['title'], 'url' => (string) $p['html_url'],
                    'state' => empty($p['merged_at']) ? (string) $p['state'] : 'merged', 'branch' => $ref,
                    'repo' => (string) ($p['head']['repo']['full_name'] ?? ''), 'created_at' => (string) ($p['created_at'] ?? ''),
                ];
            }
        }
        if (count($got) < 100) {
            break;
        }
    }
    return $out;
}

// push_target is where this user may push: the repository itself, or their fork of it.
function push_target(array $me): string
{
    $slug = config()['repo']['slug'];
    if (gh_api('GET', "repos/$slug")['permissions']['push'] ?? false) {
        return $slug;
    }
    $fork = gh_api('POST', "repos/$slug/forks", ['default_branch_only' => true]);
    $full = (string) ($fork['full_name'] ?? '');
    if (!preg_match('#^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$#D', $full) || strcasecmp(explode('/', $full)[0], $me['login']) !== 0) {
        fail('remote', 'GitHub made no fork');
    }
    return $full;
}

function push_url(string $target): string
{
    // A configured repository (a mirror, a test) is its own push target.
    return config()['repo']['url'] ?: "https://github.com/$target.git";
}
