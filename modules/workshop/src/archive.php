<?php
// Module archives: a gzip-compressed ustar file with one directory, NAME/, of plain files.
// The workshop writes and reads them itself, so nothing is ever unpacked by an outside tool:
// links, devices, extended headers and paths outside NAME/ are refused before any file is
// written, and decompression stops at the plugin limits (DECISIONS.md 33).
declare(strict_types=1);

namespace Kombinat\Workshop;

const BLOCK = 512;

// pack_module turns a file set into the bytes of NAME.tar.gz. Times, owners and order are fixed,
// so the same module always gives the same archive.
function pack_module(string $name, array $files): string
{
    ksort($files, SORT_STRING);
    $out = '';
    foreach ($files as $path => $f) {
        $out .= tar_header("$name/$path", strlen($f['data']), $f['x'] ? 0755 : 0644);
        $out .= $f['data'] . str_repeat("\0", (BLOCK - strlen($f['data']) % BLOCK) % BLOCK);
    }
    $gz = gzencode($out . str_repeat("\0", 2 * BLOCK), 9);
    if ($gz === false) {
        fail('internal', 'gzip failed');
    }
    return $gz;
}

function tar_header(string $path, int $size, int $mode): string
{
    $prefix = '';
    $name = $path;
    if (strlen($path) > 100) {
        $cut = strrpos(substr($path, 0, 156), '/');
        if ($cut === false || strlen($path) - $cut - 1 > 100) {
            fail('invalid', "$path is too long for an archive");
        }
        $prefix = substr($path, 0, $cut);
        $name = substr($path, $cut + 1);
    }
    $h = str_pad($name, 100, "\0") . sprintf('%07o', $mode) . "\0" . sprintf('%07o', 0) . "\0" . sprintf('%07o', 0) . "\0"
        . sprintf('%011o', $size) . "\0" . sprintf('%011o', 0) . "\0" . str_repeat(' ', 8) . '0' . str_repeat("\0", 100)
        . "ustar\0" . '00' . str_repeat("\0", 64) . str_repeat("\0", 16) . str_pad($prefix, 155, "\0");
    $h = str_pad($h, BLOCK, "\0");
    $sum = array_sum(array_map('ord', str_split($h)));
    return substr_replace($h, sprintf('%06o', $sum) . "\0 ", 148, 8);
}

// unpack_module reads the bytes of an archive into [name, file set] without touching the disk.
function unpack_module(string $bytes): array
{
    $lim = config()['limits'];
    $max = $lim['plugin_max_bytes'] + 2 * BLOCK * ($lim['plugin_max_files'] + 64) + 2 * BLOCK;
    $tar = str_starts_with($bytes, "\x1f\x8b") ? @gzdecode($bytes, $max + 1) : $bytes;
    if (!is_string($tar)) {
        fail('invalid', 'the archive is not gzip or goes over the plugin limits (limits.*)');
    }
    if (strlen($tar) > $max) {
        fail('invalid', 'the archive goes over the plugin limits (limits.*)');
    }
    $name = null;
    $files = [];
    $total = 0;
    for ($at = 0; $at + BLOCK <= strlen($tar);) {
        $h = substr($tar, $at, BLOCK);
        if (trim($h, "\0") === '') {
            break; // end of archive
        }
        $sum = array_sum(array_map('ord', str_split(substr_replace($h, str_repeat(' ', 8), 148, 8))));
        if (octal(substr($h, 148, 8)) !== $sum) {
            fail('invalid', 'the archive is damaged: a header checksum does not match');
        }
        $type = $h[156];
        $path = rtrim(substr($h, 0, 100), "\0");
        if (substr($h, 257, 5) === 'ustar' && trim(substr($h, 345, 155), "\0") !== '') {
            $path = rtrim(substr($h, 345, 155), "\0") . '/' . $path;
        }
        $size = octal(substr($h, 124, 12));
        if ($size < 0) {
            fail('invalid', 'the archive is damaged: a size is not a number');
        }
        $at += BLOCK;
        if ($type === '5') {
            if ($size !== 0) {
                fail('invalid', 'the archive is damaged: a directory has a size');
            }
            $path = rtrim($path, '/');
        } elseif ($type !== '0' && $type !== "\0") {
            fail('invalid', 'the archive holds something other than plain files and directories: links, devices and extended headers are refused');
        }
        $parts = explode('/', $path, 2);
        if ($name !== null && $parts[0] !== $name) {
            fail('invalid', 'the archive may hold one module directory only');
        }
        $name ??= need_name($parts[0]);
        $rel = $parts[1] ?? '';
        if ($type === '5') {
            if ($rel !== '' && path_problem($rel) !== '') {
                fail('invalid', "$path " . path_problem($rel));
            }
            continue;
        }
        if ($rel === '' || $rel === MARKER) {
            fail('invalid', "$path is not a file a module may hold");
        }
        $why = path_problem($rel);
        if ($why !== '') {
            fail('invalid', "$path $why");
        }
        if (isset($files[$rel])) {
            fail('invalid', "$path is in the archive twice");
        }
        $total += $size;
        if ($size > $lim['file_max_bytes'] || $total > $lim['plugin_max_bytes'] || count($files) >= $lim['plugin_max_files'] || $at + $size > strlen($tar)) {
            fail('invalid', "$path goes over the plugin limits (limits.*) or the archive ends early");
        }
        $files[$rel] = ['data' => substr($tar, $at, $size), 'x' => (octal(substr($h, 100, 8)) & 0100) !== 0];
        $at += intdiv($size + BLOCK - 1, BLOCK) * BLOCK;
    }
    if ($name === null || $files === []) {
        fail('invalid', 'the archive holds no module');
    }
    ksort($files, SORT_STRING);
    return [$name, $files];
}

// octal reads a numeric header field; -1 when it is not plain octal.
function octal(string $field): int
{
    $s = trim($field, "\0 ");
    return $s !== '' && preg_match('/^[0-7]{1,11}$/D', $s) ? (int) octdec($s) : ($s === '' ? 0 : -1);
}
