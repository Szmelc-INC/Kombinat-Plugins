# Kombinat-Plugins

[![check](https://github.com/Szmelc-INC/Kombinat-Plugins/actions/workflows/check.yml/badge.svg)](https://github.com/Szmelc-INC/Kombinat-Plugins/actions/workflows/check.yml)
[![license: MIT](https://img.shields.io/badge/license-MIT-105c5c)](LICENSE)

Plugins for [Kombinat MkII](https://github.com/Szmelc-INC/Kombinat), one directory each under [`modules/`](modules/), in the Ultimate Module Format.

## Use
The `workshop` module of Kombinat manages plugins from this repository:

```sh
kombinat module enable workshop
kombinat module run workshop -- list
kombinat module run workshop -- install NAME     # copied in, off
# restart kombinat serve, then:
kombinat module enable NAME
```

## Write your own
```sh
kombinat module run workshop -- create my-plugin "My plugin" "Does one thing."
kombinat module run workshop -- check my-plugin
kombinat module run workshop -- apply my-plugin        # try it here
kombinat module run workshop -- contribute my-plugin   # open a pull request
```

The same works from the Workshop tab of the web interface. Without it: copy a plugin, edit it, run `KOMBINAT_BIN=/path/to/kombinat bash tools/check.sh my-plugin`, open a pull request.

## How pull requests merge
Every non-draft pull request from a branch of this repository merges at once, by itself (`.github/workflows/automerge.yml`) or by its author with `gh pr merge --merge`. No review and no CI gate: run `tools/check.sh` locally before, or not at all. A draft waits.

## License
[MIT](LICENSE)
