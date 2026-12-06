English | [日本語](README_JA.md)

# sail-worktree

A tool for running multiple Laravel Sail projects side by side using `git worktree`.
It generates a `.env` for each worktree and automatically assigns ports so they never collide.

All output of the tool (usage, messages, warnings and errors) is in English. [README_JA.md](README_JA.md) is a Japanese translation of this document.

## Installation

```sh
go install github.com/uehatsu-info/sail-worktree@latest
```

Or clone the repository and build it:

```sh
go build -o sail-worktree .
```

## Usage

Every command except `version` prints the usage for `-h` or `--help` and does nothing else. `up` and `stop` pass their arguments to sail, so for them only a first `-h`/`--help` counts (`up -d --help` is an ordinary `up` that passes `--help` to sail, after writing `.env`); the other commands take it only on its own (`rm -y --help` is an error).

### 1. `sail-worktree init [--compose-only]` (optional in a Laravel project)

In a Laravel project you do not need to run `init`: `up`, `env`, `stop` and `rm` find the compose file and its port variables by themselves (see [Project directory](#project-directory)). Run `init` only to pin that list in a file, for example when detection misses a port (a long-syntax `published:` entry, a flow-style list such as `ports: ['${APP_PORT:-80}:80']`, or ports in an `include:`d file) or when you want to edit the list. A project without `artisan` needs the file; write it with `--compose-only` (below).

Run it in your Laravel project's directory (where `artisan` and the compose file are) or below it. It detects port variables such as `${APP_PORT:-80}` from host port mappings like `- '${APP_PORT:-80}:80'` in the compose file and writes `.sail-worktree.json` next to it. It prints "created", or "updated" when it replaces an existing file, overwriting any hand edits. Commit the file to share it with all worktrees, or delete it to go back to detection. The file wins over detection, so if `up` seems to ignore a change to the compose file, check `git status` for a forgotten, untracked `.sail-worktree.json`.

`init` indents the file as the project's `.editorconfig` says for `.sail-worktree.json` (`indent_style`, `indent_size`, and `tab_width` when `indent_size = tab`), reading the `.editorconfig` files from the project directory up to the worktree root, never above it, and stopping at one with `root = true`. Without such a setting it keeps the indentation of the file it replaces, and otherwise uses two spaces. Only the usual section names are read (`*`, `*.json`, `*.{json,yml}`, `**`, a file name, a path such as `laravel/*.json`); a section with another pattern (such as `[*.[jy]son]`) is ignored. If an `.editorconfig` on the way cannot be read (a link to a missing file, not a regular file, larger than 1 MiB, no permission), `init` warns and uses no `.editorconfig` at all, since the one it could not read might have said `root = true`. Lines always end in LF, with a final newline. A project formatter may still format the file differently in other ways, so run it on the file before you commit it, and again after each `init`.

With `--compose-only`, `init` writes the file in the current directory when it has a compose file, even without `artisan`, for a project that runs plain `docker compose` (see [Projects without Sail](#projects-without-sail)). It looks only in the current directory, never in its parents, so run it in the directory with the compose file; it refuses a directory under `vendor` or `node_modules`. A directory that already has `.sail-worktree.json`, or `artisan` and a compose file, is taken as plain `init` takes it. Detection, its limits and the refusals are those of plain `init`. When a directory further up is a project directory too (such as the Laravel app around a `docker/` directory), it warns that commands run in the current directory or below now use the new file; delete the file to go back. The not-found error of every command suggests it when the current directory has a compose file but no `artisan` and no project was found nearby.

#### The `.sail-worktree.json` file

```json
{
  "compose": "compose.yaml",
  "port_vars": [
    { "name": "APP_PORT", "default": 80 },
    { "name": "VITE_PORT", "default": 5173 }
  ]
}
```

- `compose`: the compose file, as a relative path inside the project directory (`rm` passes it to `docker compose -f`).
- `port_vars`: the variables `up` assigns ports to. `name` must be the variable the compose file uses: `up` writes that key in `.env`, so do not list other keys. It must be a shell variable name (letters, digits and `_`, not starting with a digit), and not one that has a meaning of its own (in any case): a key `up` writes itself (`COMPOSE_PROJECT_NAME`, `SESSION_COOKIE`, `APP_URL`, `SANCTUM_STATEFUL_DOMAINS`), a setting docker compose or the docker CLI reads (such as `COMPOSE_FILE`, `COMPOSE_PROFILES`, `DOCKER_HOST` or `DOCKER_CONTEXT`; other names such as `DOCKER_WEB_PORT` or `COMPOSE_WEB_PORT` are fine), a build setting of BuildKit or buildx (such as `BUILDKIT_PROGRESS` or `BUILDX_BUILDER`), a proxy setting (`HTTP_PROXY`, `HTTPS_PROXY`, `FTP_PROXY`, `NO_PROXY`, `ALL_PROXY`), `SSH_AUTH_SOCK`, `SAIL_FILES`, `PATH`, `HOME`, `SHELL`, `USER`, `PWD`, `IFS`, `UID`, a Windows name that docker needs there (`SYSTEMROOT`, `USERPROFILE`, `PROGRAMFILES`, `PROGRAMDATA`), or a setting Sail's script reads (`APP_SERVICE`, `APP_USER`, `WWWUSER`, `WWWGROUP`, `APP_ENV`, `SAIL_DOCKER_BINARY`, `SAIL_SKIP_CHECKS` and the `SAIL_SHARE_*` settings of `sail share`). Only `SAIL_SHARE_SERVER_PORT` ends in `PORT`, so it is the only one detection can find in the compose file: then `up` and `init` refuse to run (rename the variable in the compose file), while `stop` and `rm` still work. `default` (1 to 65535) is the port the compose file uses when the variable is unset; the search for a free port starts at `default` + 1. List each variable once (names are compared case-insensitively). A file with any other name or default, or with a repeated name, is refused.

You can write the file by hand, for example to add a port that detection does not find; running `init` later replaces it with what it detects.

### 2. `sail-worktree up [args...]`

Run it in an existing worktree, in the project directory (or below it).

```sh
git worktree add ../myapp-feature-x feature-x
cd ../myapp-feature-x
composer install
sail-worktree up -d
```

- The compose file and the port variables come from `.sail-worktree.json` if there is one; otherwise they are detected from the compose file on every run (only `- ...` list lines with a host port mapping such as `'${APP_PORT:-80}:80'` count, so a usual `environment:` entry such as `- DB_PORT=${DB_PORT:-3306}` is not rewritten). Without the file, a branch whose compose file adds or removes a port variable gets its ports assigned on the next `up`, or released from the registry (the old line in `.env` stays).
- If `.env` does not exist, it is copied from the main worktree's `.env` (or `.env.example` if that is missing). The main worktree must have the project at that path (`.sail-worktree.json`, or `artisan` with a compose file); otherwise `up` stops before it writes anything and asks you to create `.env` in the worktree first, because Sail runs `.env` as shell code and a file from an unrelated directory must not become it. The source may be a symbolic link, but it must lead to a regular file: `up` refuses anything else (such as a FIFO, which it would wait on). `.env.example` is used only when there is no `.env` at all: a `.env` that is a symbolic link to a missing file (for example on a disk that is not mounted) stops `up` before it writes anything, so fix the link or create `.env` in the worktree first.
- In a bare repository with linked worktrees (`git clone --bare`, then `git worktree add`), there is no main worktree checkout: every worktree is a linked one, `.env` is copied from the worktree's own `.env.example` (a regular file only, not a link; without one, create `.env` first), and nothing is recorded as a main worktree (so no worktree uses the default ports). `status` says that the repository is bare instead of naming a main worktree.
- Nothing is written when `vendor/bin/sail` is missing. For a project that runs plain `docker compose` without Sail, use `env` instead (see [Projects without Sail](#projects-without-sail)).
- On native Windows, `up` (and `env` and `stop`) refuses to run before it reads or writes anything; run sail-worktree inside WSL2 (see the [Notes](#notes)).
- Each port variable gets a free port. The search starts at the default value + 1, leaving the default value to the main worktree.
- A port variable is written on the line that already sets it in `.env`; one that `.env` does not set yet is appended at the end. A line that refers to a port variable (`${NAME}`, `$NAME`, `${NAME:-...}`) must come below the line that sets it: above it, docker compose and Sail see an empty value (or the reference's default), and other `.env` loaders do not see the value either. So list the port variables near the top of `.env.example` and the main worktree's `.env`, above every line that refers to them (see [Projects without Sail](#projects-without-sail)). When the written `.env` refers to a port variable above the line that sets it, `up` prints a warning to stderr before Sail runs, naming the variables only (never a value or the line). It changes nothing and does not change the exit status. `.env` is read line by line, as for the other checks: a reference in a single-quoted value is not counted (compose, bash and the usual loaders do not expand it), and a line inside a multi-line quoted value counts as a line of its own.
- Ports already assigned to other worktrees and ports in use on the host are skipped.
- `COMPOSE_PROJECT_NAME` is set, and the port in `APP_URL` is updated.
- `SESSION_COOKIE` is set to `<COMPOSE_PROJECT_NAME>-session` (an existing value is overwritten). Cookies are shared across ports on `localhost`, so without a distinct name the logins of different worktrees interfere with each other.
- When `up` updates `APP_URL` (above) and `.env` sets `SANCTUM_STATEFUL_DOMAINS`, `up` appends the new `APP_URL`'s `host:port` to it (only the host on the scheme's default port) and prints `SANCTUM_STATEFUL_DOMAINS: added <entry>`. Laravel Sanctum adds `APP_URL` by itself only when the variable is not set, so without this, cookie authentication fails in the worktree.
  - Nothing is added when an entry already matches under Sanctum's rule (wildcards and `__SANCTUM_CURRENT_REQUEST_HOST__` count), when the variable is absent, or when its value turns stateful domains off (empty, `null`, `false`, `true`, `empty`, the same words in parentheses such as `(null)`, or only commas).
  - A value that is not a plain list (a variable such as `${APP_URL}`, a comment, a quote inside, a space outside quotes, ...), or an `APP_URL` host that is not a plain host name or IP address (other characters, an IPv6 zone, an IPv4-mapped IPv6 address), is left alone with a warning that says what to add. The warning repeats on every `up` until the value contains that entry as an element of its own (add it by hand inside the quotes of a quoted value with no comment after them, or to an unquoted value that has no spaces, tabs, `#` or quotes at all) or, for a host warning, until `APP_URL` changes.
  - Existing entries are never removed: an entry for an older port stays, and entries for other ports (such as the Vite port) are not updated.
- Shell variables with the same names as the port variables, every `COMPOSE_*` variable and `SAIL_FILES` are removed from the environment passed to `sail` (also for `stop`) and to `docker compose` in `rm`, because they take precedence over `.env`. `DOCKER_HOST`, `DOCKER_CONTEXT`, the proxy variables and `SSH_AUTH_SOCK` are kept on purpose.
- Assigned ports are reused on subsequent runs. A recorded value that is not a port number (1 to 65535, from a hand-edited registry) is replaced by a new port.
- Finally, it runs `vendor/bin/sail up <args>`.
- The arguments after `up` are passed on to `sail up`, that is `docker compose up`. So `sail-worktree up -d --wait` returns only once the services are running, and healthy for those with a healthcheck (the database services in Sail's generated compose file, such as `mysql`, `pgsql`, `mariadb` and `redis`, have one), for example `sail-worktree up -d --wait && vendor/bin/sail artisan migrate`. `--wait-timeout <seconds>` limits the wait; when the services do not get there, docker compose fails and sail-worktree exits with a non-zero status.

### 3. `sail-worktree stop`

Runs `sail stop`.

Except on native Windows, where it refuses to run as `up` does, `stop` does not refuse anything: it never writes `.env` and stopping is easy to undo. Instead, in a non-main worktree it prints a warning to stderr when `.env` (a regular file of at most 1 MiB only; links, FIFOs and larger files are not read, and the warning then says that `.env` was not checked) has `COMPOSE_FILE`, `COMPOSE_ENV_FILES` or `SAIL_FILES`, or when its `COMPOSE_PROJECT_NAME` differs from the name recomputed for this worktree, since `sail stop` could then stop another project. The warning is best effort (a shell expression in `.env`, or `.env.$APP_ENV`, is not detected) and is not printed in the main worktree.

### 4. `sail-worktree rm [--registry-only] [-y]`

Removes the containers, networks, volumes (including DB data) and built images, and releases the assigned ports.
Equivalent to `docker compose --project-name <name> --project-directory <project directory> -f <compose> down -v --rmi local --remove-orphans`. Use `-y` to skip the confirmation prompt.
`.env` is not deleted.
With `--registry-only`, `rm` only releases this worktree's record in the port registry (as `rm` does after docker) and runs no docker: containers, networks, volumes and images are left alone (`docker compose ls -a` lists them). It does not read `.env` or the configuration, so it works whatever name `.env` holds, without `.env`, and on native Windows. It still refuses to run in the main worktree. It lists the record's ports and asks first (`-y` skips that); without a record it says so and exits with status 0. If the record changed between the prompt and the release (another `up` recorded it again), nothing is released; run it again. A port that a running container still binds is skipped by the next `up` of another worktree, which tests that it can bind each port; the port of a stopped container is not, so do not start that container again.
Because this is irreversible, `rm` refuses unless `COMPOSE_PROJECT_NAME` in `.env` equals the name recomputed for this worktree (a hand-edited name, a name copied from another worktree, or a moved worktree is refused), and unless `.env` has none of `COMPOSE_FILE`, `COMPOSE_PROFILES`, `COMPOSE_ENV_FILES`, `SAIL_FILES`. (`up` accepts `COMPOSE_PROFILES`, but `rm` does not: delete that line before `rm`.) `rm` also refuses a `compose` file that is not a regular file inside the project directory once its links are followed (for example a link to a file outside the project directory, or a link to a directory outside it). All of these checks run before the confirmation prompt. When the name does not match, the error says how to recover: normally set `COMPOSE_PROJECT_NAME` in `.env` back to the name it shows (without quotes); only to remove a project that an older version created under a different name does it show a manual `docker compose -p <name> down -v ...` command, and only if the name consists of safe characters (lowercase letters, digits, `_`, `-`; a name with capitals may differ from the one compose actually uses). Check with `docker compose ls -a` that the project is this worktree's and not another's before running it. On native Windows the error shows neither of these remedies, because the name in `.env` is then most likely the one `up` wrote inside WSL2, whose project runs on the same Docker daemon: it says to run `rm` inside WSL2, and that a record an older version wrote on Windows is released by `rm --registry-only` (see the [Notes](#notes)); when `.env` is missing, the error there does not point to `up` either. When `up` refuses a `COMPOSE_FILE`-style line, the error tells whether it came from this worktree's `.env`, the main worktree's `.env` or its `.env.example`, and how to fix it.

### 5. `sail-worktree version`

Prints the version (the tag for `go install ...@vX.Y.Z`; a local `go build` prints `(devel)` or a pseudo-version such as `v0.0.0-<date>-<commit>`). Pin a tag in your project instead of `@latest`.

## Projects without Sail

### `sail-worktree env`

`env` does what `up` does up to and including saving `.env` and the registry, and runs neither Sail nor docker. Use it in a project that runs plain `docker compose`, such as a [Laravel Rust](https://laravel.com/rust/docs) project, whose `compose.yaml` holds the app, the queue worker, Vite and MySQL and which has no `vendor/bin/sail`.

```sh
git worktree add ../myapp-feature-x feature-x
cd ../myapp-feature-x
sail-worktree env && docker compose up -d --wait
```

- `env` takes no arguments. Everything the [`up`](#2-sail-worktree-up-args) section says up to the saved registry holds for it: it refuses what `up` refuses, in the same order (native Windows, the main worktree, the configuration, a linked `.env`, `COMPOSE_FILE`, `COMPOSE_ENV_FILES` and `SAIL_FILES` in `.env`, ...), copies a new `.env` from the same source, writes the same keys (the port variables, `COMPOSE_PROJECT_NAME`, `SESSION_COOKIE`, and `APP_URL` and `SANCTUM_STATEFUL_DOMAINS` under the same conditions) and records the main worktree's ports the same way. It does not need `vendor/bin/sail`. It prints the ports, then the project directory to run `docker compose` in. It prints the same warning as `up` about a port variable referred to above the line that sets it (see the next bullets).
- A project without `artisan` is found only through `.sail-worktree.json` (see [Project directory](#project-directory)). Run `sail-worktree init --compose-only` in the directory with the compose file to write it, then commit it, in the main worktree too: a new worktree's `.env` is copied from the main worktree only when its directory is a project. Detection has the [limits of `init`](#1-sail-worktree-init---compose-only-optional-in-a-laravel-project): add a port it misses by hand. For the compose file above it writes:

  ```json
  {
    "compose": "compose.yaml",
    "port_vars": [
      { "name": "APP_PORT", "default": 8000 },
      { "name": "FORWARD_DB_PORT", "default": 3306 },
      { "name": "VITE_PORT", "default": 5173 }
    ]
  }
  ```

- Run `docker compose` in the project directory, so that it finds the compose file and reads the `.env` that `env` wrote (the project name and the ports come from there). If `compose` names a file that docker compose does not find there by itself (another name, or a file in a subdirectory), give both: `docker compose --project-directory . -f docker/compose.yaml up -d --wait`.
- Do not export the port variables, `COMPOSE_*` variables or `SAIL_FILES` in your shell: your own `docker compose` takes them over `.env` (sail-worktree removes them only for the Sail and docker commands it runs itself). `env` prints a warning to stderr when the environment has one, naming the variable but never its value (names are compared without regard to case, as when they are removed).
- Where the app reads a port inside a URL, refer to the variable instead of writing the port, for example `DATABASE_URL=mysql://user:pass@127.0.0.1:${FORWARD_DB_PORT}/db` instead of `...:3306/db`. Otherwise a worktree's commands on the host (migrations, tests) reach the main worktree's database. Do the same in `.env.example` and in the main worktree's `.env`, because a new worktree's `.env` is copied from them. This works only where the app's `.env` loader expands `${NAME}`; check the one your app uses.
- Define each port variable **above** every line that refers to it, and list the port variables near the top of `.env.example` and the main worktree's `.env`:

  ```dotenv
  APP_PORT=8000
  FORWARD_DB_PORT=3306
  VITE_PORT=5173

  DATABASE_URL=mysql://user:pass@127.0.0.1:${FORWARD_DB_PORT}/db
  ```

  `env` then updates them in place. A port variable that `.env` does not set yet is appended at the end, below the lines that refer to it. A reference above the line that sets the variable is expanded to an empty value: docker compose warns that the variable is not set, and the app's loader may say nothing. The URL then has no port, and a client falls back to its default port (3306 for MySQL), which may be another project's database on the same host, with the same default credentials. `env` and `up` warn when the `.env` they wrote has such a reference (names only; see [`up`](#2-sail-worktree-up-args)), and `status` and `check` warn about one in the main worktree's `.env` too (`status` also in the worktree's own); move the lines yourself, in `.env` and in the file it was copied from.
- `status` and `check` suggest `up` to give a worktree other ports, and name `env` next to it for a project without Sail.
- To release a worktree's ports, run `sail-worktree rm --registry-only` in it (it runs no docker), or `prune` after removing the worktree. `stop` runs `vendor/bin/sail stop` and so needs Sail; use `docker compose stop`. Plain `rm` does not need Sail: it runs `docker compose ... down -v --rmi local --remove-orphans` itself, with the same checks as in a Sail project, and removes the volumes.

## Inspecting worktrees

`ps`, `ports` and `status` only read. They never write `.env`, `.sail-worktree.json` or the registry, and never source `.env`. `check` and `prune` write only the registry.

### `sail-worktree ps [--all] [--json] [--no-docker]`

Lists the worktrees and main worktrees recorded in the port registry, which is a view of `registry.json` and not `docker ps`. A main worktree (recorded by `up` or [`check`](#sail-worktree-check)) comes first, marked `(main)` in the `WORKTREE` column; it shows the recorded ports, which `up` keeps free, not a fresh read of its `.env`. Its `STATE` is `-` (docker is not asked: its compose project name depends on its `.env`, which is not read), `stale` / `unattributed` as below, `replaced` for a record that another record replaced, or `not-project` for a record of a directory that is not a project (see [`check`](#sail-worktree-check); both still hold their ports until [`prune`](#sail-worktree-prune--y) removes them).

```
WORKTREE      SUBDIR  BRANCH  PORTS                             STATE    DIR
myapp (main)  .       main    APP_PORT=80 FORWARD_DB_PORT=3306  -        /work/myapp
myapp-x       .       feat-x  APP_PORT=81 FORWARD_DB_PORT=3307  running  /work/myapp-x
```

- Without `--all` it shows the projects of the repository you are in (the `SUBDIR` column tells projects of one repository apart); entries of other repositories are not shown. Run it anywhere inside the repository; no `.sail-worktree.json` or Laravel project is needed. `--all` shows every entry of the registry, also outside a repository, and runs `git worktree list` in the other entries' directories (not on Windows, nor with git before 2.36; see the [Notes](#notes)).
- `STATE` is `stale` for an entry whose worktree or directory is gone (or that git lists as prunable) or whose key is not a valid path, `unattributed` (only with `--all`) for a directory that exists but that git does not place in a worktree (not a repository, git failed, or another repository on Windows or with git before 2.36, where git is not run), and otherwise docker's view of the entry's compose project, asked once with `docker compose ls -a` (`COMPOSE_*` variables are removed from its environment): `running` (a container runs), `stopped` (containers exist, none is `running`; paused or restarting ones count as stopped), `down` (docker knows no such project) or `unknown` (docker could not be asked: not installed, not running, too slow; this never fails `ps`). The project is looked up by the name recomputed for the worktree, so a worktree whose `.env` has another `COMPOSE_PROJECT_NAME` can show `down` while it runs. `DOCKER_HOST`, `DOCKER_CONTEXT` and `DOCKER_CONFIG` are kept on purpose, so the state is that daemon's view (a remote one is reached over the network, for at most 10 seconds). `--no-docker` does not ask docker and shows `-`. A stale entry still holds its ports until `rm` releases them, `prune` removes it (when its directory is gone or its key is invalid) or you edit the registry. Entries that are gone or invalid and cannot be attributed to this repository are counted in a note on stderr; use `--all` to list them.
- Keys that an older version recorded under a symlinked path are folded into their real path in memory only; the registry is not rewritten. A main worktree key that goes through a symbolic link is `replaced` when its real path has a record of its own, or is a former project root that the project moved out of (see [`check`](#sail-worktree-check)), and otherwise `not-project` when it leads to a directory that is not a project; otherwise it is shown under its real path (one alias per path; a second one keeps its own row, as `check` counts it).
- In `PORTS`, a recorded value that is not a port number (1 to 65535, from a hand-edited registry) is marked, such as `APP_PORT=70000(invalid)`: `up` replaces it, and `ports`, `check` and `status` ignore it. `--json` shows the value as it is.
- `--json` prints an array of objects with the fields `kind` (`worktree` or `main`), `dir`, `worktree`, `subdir`, `branch` (`(detached)` for a detached HEAD, empty when unknown), `ports` (an object), `name` (the compose project name; empty for a main worktree) and `state`.

### `sail-worktree status [--no-docker]`

Shows how the current worktree is set up and reports what is wrong with it. Run it in the project directory (or below it), like `up`; it works in the main worktree too, where it only says that `up`, `env` and `rm` do not run there and that `check` records its ports, and warns when its `.env` refers to a port variable above the line that sets it (see below; a `.env` that is a symbolic link is not read).

```
project directory: "/work/myapp-x"
worktree:          myapp-x (branch feat-x)
main worktree:     "/work/myapp"
compose project:   myapp-myapp-x-1a2b3c
configuration:     .sail-worktree.json, compose file "compose.yaml"
docker:            running
.env:              ok
ports:
  APP_PORT             env=81 registry=81 host=in use by this project
APP_URL:           "http://localhost:81"
```

- It shows only a fixed list of facts (paths, the compose project name, the assigned ports, `APP_URL` without credentials, query and fragment); other `.env` values are never printed.
- `problems:` lists what `up` would fix or refuse; any problem is reported after the whole report with `error: found N problem(s)` and exit status 1: a configuration error; `.env` missing, a symbolic or hard link, or not a regular file (a link is not read), or larger than 1 MiB (not read); `COMPOSE_FILE`, `COMPOSE_ENV_FILES` or `SAIL_FILES` in `.env`; `COMPOSE_PROJECT_NAME` missing or different from this worktree's name; a port variable that is missing or not a number in `.env`, different from the registry, not in the registry, or also recorded for another entry or for a main worktree (of any repository; the next `up` moves it; a record that another record replaced is labelled `replaced by` that record, and one of a directory that is not a project `not a project`); an `APP_URL` that does not use `APP_PORT`; and a `SANCTUM_STATEFUL_DOMAINS` that lacks the entry for `APP_URL` (the same rule as `up`). The hints name `up` and, for a project without Sail, `env` (they do not look for `vendor/bin/sail`). On native Windows the hints say to run them and `status` inside WSL2, and a warning says why: WSL2 sees the worktree under another path, so another project name, and has a registry of its own (see the [Notes](#notes)); a second warning, only when the registry has such a record of the worktree (one that `rm --registry-only` would release), says how to release a worktree record that an older version's `up` wrote into the Windows registry, which `up` and `env` inside WSL2 do not release.
- The report ends with `warnings:` and then `problems:`. `warnings:` do not change the exit status: a port that cannot be bound while the project is not running (another process may use it; a permission error looks the same), the `SANCTUM_STATEFUL_DOMAINS` value that `up` only warns about, and a port variable that `.env` sets on more than one line (`status` shows the first line, but Sail and compose use the last; `up` and `env` keep only the first; read line by line, as `check` does), and a port variable that `.env` refers to above the line that sets it (the warning of [`up`](#2-sail-worktree-up-args), names only; in the main worktree too, whose `.env` every new worktree copies). A port is not probed while docker says the project is running, nor when docker could not be asked (`unknown`) or with `--no-docker` (the `docker:` line then says `not asked`, and the ports show `host=not probed`).
- The docker state is the one `ps` shows (see above). To see whether a port is free, `status` binds it for an instant and closes it again; nothing is written to disk, but a firewall may notice the bind.

### `sail-worktree ports [PORT] [--all] [--json] [--no-docker]`

Lists the ports recorded in the registry, one row per port variable, sorted by port: which entry records it and whether this host can bind it. Like `ps` it works anywhere inside the repository and shows the repository you are in (`--all`: every entry).

```
PORT  VARIABLE         WORKTREE  SUBDIR  STATE    HOST                       CONFLICT
81    APP_PORT         myapp-x   .       stopped  unavailable (php pid 123)  -
82    APP_PORT         myapp-y   .       running  in use by this project     -
3307  FORWARD_DB_PORT  myapp-x   .       stopped  free                       -
```

- `HOST` is `free`, `unavailable` (the port cannot be bound: in use, or not allowed to bind), `in use by this project` (docker says the project runs, so its own port is not probed) or `invalid` (the recorded value is not a port number from 1 to 65535, which only a hand-edited registry has; it is neither probed nor looked up, and never counts in `CONFLICT`, as `check` ignores it too). For an unavailable port, on Unix and if `lsof` can see it, the name and pid of the first listening process are added (`lsof` is only called for such ports; without it, or on Windows, you get plain `unavailable`; `status` calls the same condition `cannot bind`). Every port is bound for an instant and closed again; nothing is written to disk, but a firewall may notice the bind.
- `STATE` is the one `ps` shows (including `stale` for entries whose worktree is gone, which still hold their ports); `--no-docker` does not ask docker, so a running project's own ports are probed too and may show as `unavailable`; the same happens on Windows or with git before 2.36 with `--all` for other repositories' projects, whose entries are `unattributed`.
- Main worktrees' ports are listed too (`WORKTREE` is marked `(main)`, `STATE` is `-`, `replaced` or `not-project` as in `ps`). They are probed like any other port, so a running main worktree's port shows as `unavailable`.
- `CONFLICT` is `yes` when the port is recorded more than once among the listed rows: by two entries (a main worktree included), or by two variables of one entry. `up` never assigns the same port twice, so between worktrees this points at a hand-edited registry or an alias that was not merged; a worktree on a main worktree's port is moved by its next `up`. With `--all`, every recorded entry is compared, as in `check` (which leaves out records of directories that are gone; this list counts them in `CONFLICT`, and `status` still counts them as other holders). A main worktree record that another record replaced (`STATE` `replaced`) or whose directory is not a project (`STATE` `not-project`) is never a conflict here, as in `check`; `status` still counts it.
- With `PORT` (digits only, 1 to 65535) only that port is shown; if nothing records it (also when only another repository does, without `--all`), one row without a variable still tells whether the host can bind it (`STATE` `-`; in `--json`, `kind` is `none`, `state` is `-` and `variable`, `worktree` and `subdir` are empty).
- `--json` prints an array of objects with the fields `kind` (`worktree`, `main`, or `none` for the row of a port nothing records), `port`, `variable`, `worktree`, `subdir`, `state`, `host` (the four values above), `process` (empty when unknown), `pid` (0 when unknown) and `conflict`.

### `sail-worktree check`

Records the main worktree of the project you are in, then reports ports that more than one main worktree or worktree uses, across every repository in the registry. Like `up`, run it in the project directory (or below it), in the main worktree or in a linked one: this is how a repository that you use only in its main worktree becomes known. Anywhere else, such as the repository root of a project in a subdirectory or outside a repository, it records no main worktree (a warning says why and where to run it), but still updates the recorded ones as described below and reports. In a bare repository it records none either, since there is no main worktree checkout (a warning says so).

```
recorded main worktree: "/work/shop"
registry: 2 main worktree record(s), 1 worktree record(s)
conflicts:
  port 80: main worktree "/work/blog" APP_PORT, main worktree "/work/shop" APP_PORT
    keeps it: main worktree "/work/blog" APP_PORT
    fix: set APP_PORT=82 in the .env of "/work/shop"
problems:
  - port 80 is used 2 times
error: found 1 problem(s)
```

- It writes only the registry: under the same lock as `up`, replaced atomically, and only when the record changed. It never writes `.env` or `.sail-worktree.json`, never sources `.env`, and runs neither docker nor sail. If another run holds the lock for longer than the wait, `check` records and updates nothing, reports on the registry as it is, and says under `warnings:` that the report may be based on records that updating would have changed. Any other failure to take the lock (no permission, a read-only file system; on Windows also an access error that is still there when the wait ends) is an error: only the warnings collected until then are printed, and nothing is reported.
- What is recorded for a main worktree: for each port variable, the value in its `.env` (from the last line of the key, which Sail and compose use), or the compose default when `.env` does not set it (or there is no `.env`); an invalid value reserves nothing. A `.env` that is a link, not a regular file or larger than 1 MiB is not read, and the previous record is kept (a warning says so for the repository you are in). The main worktree must have the project directory at the same relative path, and it must be a project there (`.sail-worktree.json`, or `artisan` with a compose file); otherwise nothing is recorded (`check` warns that the main worktree has no project directory there). `up` records the same, when it runs in a linked worktree; like `check`, it reads that `.env` before it waits for the lock and keeps a record that another run changed meanwhile (the next `up` or `check` updates it). The port variables are those of the configuration of the worktree you run in, which may be a branch's: a variable that it does not have stays in the record (its value still read from the main worktree's `.env`), so a branch without it does not free the main worktree's port. Only `check` run in the main worktree itself records exactly the main's variables, which drops one that the main no longer has.
- The first holder keeps the port: main worktrees before worktrees, each in path order. For a worktree, the fix is to run `sail-worktree up` in it, or `sail-worktree env` in a project without Sail (it assigns another port; on native Windows the fix says to run `up` or `env` and then `check` inside WSL2, which has a registry of its own, and first to release the record in the Windows registry, which an older version's `up` wrote and `up` and `env` inside WSL2 do not release: by `rm --registry-only` on Windows; see the [Notes](#notes)). For a main worktree, `check` proposes a port that no record uses and that this host can bind (bound for an instant and closed again); set it in that `.env` yourself and restart its containers. A variable name that is not a plain shell name is only quoted.
- On every run that takes the lock, `check` also updates every recorded main worktree from its `.env` (links are not followed; a record that another run changes while `check` waits for the lock, the one of the repository you are in included, is kept as the newer one and left for the next `check`), so a port changed there since is seen, and `up` avoids it from then on. A port variable added to the configuration is seen after the next `up` or `check` in that repository's project directory. A variable that only the main worktree's record keeps (see above) is updated from the main worktree's `.env` as well, by `up` and `check` in its linked worktrees too (unless the record changed while they waited for the lock, or that `.env` could not be read), and dropped or re-recorded by `check` run in the main worktree.
- A port variable that a recorded main worktree's `.env` sets on more than one line is listed under `warnings:` (the variable and the directory, not the values): Sail and compose use the last line, Laravel's Dotenv the first, so keep only one. `.env` is read line by line, so a line inside a multi-line quoted value that looks like `NAME=...` counts too (as it does for the port that is recorded). A port variable that a recorded main worktree's `.env` refers to above the line that sets it is listed there too (the warning of [`up`](#2-sail-worktree-up-args), names only), as every new worktree copies the line from there. Like the update above, both use the variables of the record, so a main worktree that this run records for the first time is checked from the next run. They do not change the exit status.
- Two repositories whose main worktrees both use the compose defaults (`APP_PORT` 80, `FORWARD_DB_PORT` 3306 and so on) conflict: they cannot run at the same time. Give one of them other ports if you run them together; if you never do, the report is expected.
- A record whose directory no longer exists (or whose key is not a path this tool uses; see the Notes on Windows network paths) is listed under `warnings:` and is not a conflict; `up` still keeps its ports free. So is a main worktree record that another record replaced, which a move leaves behind: one whose path goes through a symbolic link to a directory that has its own record of a project (you moved `~/work` and left a `~/work` link), or a directory that is no longer a project (no `.sail-worktree.json`, nor `artisan` with a compose file) with a main worktree record of a project below it (you moved the project from the repository root into `laravel/`), or a path through such a link to such a directory that has no record of its own (you did both). So is a main worktree record of a directory that is not a project at all, which older versions could record (for example when the main worktree had an unrelated directory at the project's relative path); `check` does not update its ports from its `.env` either. A linked worktree in a main worktree's record whose directory is gone (or whose key is not a path this tool uses) is listed there too, although it holds no ports. Remove such records with [`prune`](#sail-worktree-prune--y).
- The exit status is 1 when there is a conflict (`error: found N problem(s)`); warnings do not change it. An error (a broken registry, a lock that cannot be created) also exits with 1.

### `sail-worktree prune [-y]`

Removes the registry records that `check` lists under `warnings:`: worktree and main worktree records of directories that no longer exist (a deleted clone, a worktree removed with `git worktree remove` instead of `rm`) or whose key is not a path this tool uses, main worktree records that another record replaced or whose directory is not a project (see [`check`](#sail-worktree-check)), and, in a main worktree's record, linked worktrees whose directory is gone or whose key is not a path this tool uses. Each main worktree line says why. Run it anywhere.

```
these registry records are stale:
  worktree "/work/shop-old" (ports: APP_PORT=81 FORWARD_DB_PORT=3307)
  main worktree "/work/blog" (ports: APP_PORT=80): it is not a usable local directory
prune removes only these records from the registry; it does not touch containers, networks or volumes (find those of a removed worktree with `docker compose ls -a`).
Remove these records? [y/N] y
removed 1 worktree record(s), 1 main worktree record(s), 0 linked worktree entr(ies)
```

- It asks before it removes anything (`-y` skips the question); with nothing to remove it says so and exits 0.
- It writes only the registry: under the same lock as `up`, taken after you answer, and replaced atomically. The registry is read again under the lock, and only listed records that are still recorded and still unusable are removed (others are reported as `kept`). A replaced main worktree record is checked again after you answer, and is removed only if it has not changed since the list and the record that replaces it is still there, or that record is itself removed in the same run as a replaced record whose own replacement stays (so one run removes a chain of them). A main worktree record of a directory that is not a project is checked again under the lock, and is removed only if it has not changed since the list and the directory is still not a project. It never writes `.env` or `.sail-worktree.json` and runs neither docker, sail nor git, so the containers, networks and volumes of a removed worktree stay; find them with `docker compose ls -a` and remove them yourself.
- A worktree record that an older version made under a symbolic link to a directory that exists is not removed (`check` does not warn about it either); the next `up` in that worktree moves it to the real path. The same holds for such a path in a main worktree's list of linked worktrees. A main worktree record whose path goes through such a link before its last element is removed only when the real path has its own record of a project, or is no longer a project with a main worktree record of a project below it, or is not a project at all (removed as not a project, as for a direct path); until then it is the only record of that main worktree and keeps its ports. A directory that is only out of reach for the moment (an unmounted disk) counts as gone, and a main worktree that has no project at that path for the moment (its checkout is on a branch without it) while a project below it has a record counts as replaced; without such a record it counts as not a project. So read the list before you answer: its ports are free until the checkout has the project again and `up`, or `check` in that repository, records it again. A marker file that decides the test (`.sail-worktree.json`, `artisan`, or the compose file next to `artisan`) and is a symbolic link is not followed, and the record is then kept; in a record that would replace another, such a link counts as a project. A record that is not a project itself (for example, its `.sail-worktree.json` is a directory) replaces no other record.

## Project directory

The Laravel project does not have to be at the root of the repository. Every command looks for its project directory from the current directory upwards and stops at the worktree root:

1. the nearest directory with `.sail-worktree.json`, if there is one anywhere up to the worktree root;
2. otherwise the nearest directory with `artisan` and a compose file (`compose.yaml`, `compose.yml`, `docker-compose.yml` or `docker-compose.yaml`, the first one that exists).

`init` writes into the nearest directory of either kind, never into a directory that has only a compose file (such as `.devcontainer/`); only `init --compose-only` writes into such a directory, and only into the current one. Directories under `vendor` and `node_modules` are skipped, and a `.sail-worktree.json`, or a compose file next to `artisan`, that exists but is not a regular file is an error. `.env`, `vendor/bin/sail`, the compose file and the port assignments all belong to the project directory.

```
myapp/                  <- worktree root
|-- docs/
`-- laravel/            <- project directory
    |-- artisan
    |-- compose.yaml
    `-- vendor/
```

```sh
cd myapp                                    # the main worktree
git worktree add -b feature-x ../myapp-feature-x
cd ../myapp-feature-x/laravel
composer install
sail-worktree up -d
```

- A branch without your committed `.sail-worktree.json` (one created before that commit) silently falls back to detection, so a hand-added port or a custom `compose` path is not used there (a custom path that is not a standard name gives a not-found error). Merge that commit into the branch, or rebase the branch onto it.
- A `.sail-worktree.json` further up wins over a nearer Laravel project, and `up`, `env`, `stop` and `rm` warn about it. Ignore the warning if the nearer app is unrelated; to use that app instead, run `sail-worktree init` in it (it then becomes the project).
- The main worktree needs the project at the same relative path: `up` copies `.env` from `<main worktree>/laravel/.env` (or `.env.example`), and only if `<main worktree>/laravel` is a project directory (otherwise create `.env` in the worktree first). That directory must not resolve outside the main worktree (followed through symbolic links; Windows junctions are not followed). Only the directory is checked: a `.env` there that is itself a link is followed, as for a project at the root.
- A project directory that resolves outside the worktree is an error. As with the compose check, a link swapped in after these checks is not caught.
- When you run `up`, `env`, `stop` or `rm` below the project directory (for example in `laravel/app`), it prints `project directory: "<path>"` to stderr.
- When no project directory is found, the error names the subdirectories that would be found, and the directories on the way up that have only `artisan` or only a compose file, so running a command at the worktree root tells you where to go. When the current directory has only a compose file and no project was found nearby, it suggests `init --compose-only`.
- The project name is `<main worktree name>-<worktree name>-<hash of the project directory>`, where the two names are lower-cased, each run of characters other than `a-z`, `0-9`, `_` and `-` becomes one `-`, and `-` and `_` are trimmed at both ends. When nothing is left (worktree names without an ASCII letter or digit), `wt` is used instead. For a project at the worktree root this is the same name as before. In a bare repository the main worktree name is the bare directory's (`myapp.git` gives `myapp-git`).

## Notes

- `up`, `env` and `rm` cannot be run in the main worktree.
- `.env` safety: `up`, `env` and `rm` refuse a `.env` that is a symbolic link or (on Unix) has other hard links (so the main worktree's `.env` is never rewritten through a link), and they read it without following a link, so a link put in its place while `up` waits for another run is refused as well (on Windows, only one that is already there when `up` looks at `.env` again), and `up` and `env` also refuse `COMPOSE_FILE`, `COMPOSE_ENV_FILES` and `SAIL_FILES` (with them, compose would not read the ports and project name `up` writes). `stop` does not check this, but note that Sail `source`s `.env` (or `.env.$APP_ENV`) as shell code, so a symlinked `.env` runs its target as shell code whether you use this tool or call `sail` directly; keep `.env` a real, trusted file. A new `.env` is created with mode 0600; an existing file keeps its mode (run `chmod 600 .env` yourself for one created by an older version). If a key that `up` writes appears on several lines, `up` keeps the first and drops the rest, so duplicate lines cannot disagree (Sail uses the last value, Laravel's Dotenv the first). Every `.env` this tool reads (the worktree's own, the main worktree's and `.env.example`) must be at most 1 MiB: a larger one is refused, never read in part, and the message says so.
- `compose` in `.sail-worktree.json` must be a relative path inside the project directory; it, or the detected compose file, is what `rm` passes to `-f`. Only that one file is passed, so `compose.override.yaml` is not read by `rm`: volumes defined only there are left behind. `rm` follows links first: it refuses a file whose real path is outside the project directory or is not a regular file, and it passes the real path to `-f`. Only `rm` is guarded this way, because `up` and `stop` run `sail`, which finds the compose file by itself and does not pass `-f`. See also the bullets below.
- Limits: Windows junctions are not followed, so they are not detected; a broken link named `compose.yaml` is skipped, so a `docker-compose.yml` next to it is used; a link swapped after the check is not caught; relative `include:` and `extends:` paths in a compose file reached through a link are resolved from the directory of its target; and what the compose file refers to (`include:`, `extends:`, `env_file:`, volumes and so on) is not checked.
- A compose file that is a hard link to a file outside the project directory is not detected, by choice: only a link count could reveal one, and that count would also flag files that are shared through a hard link on purpose, so `rm` does not check it for `compose`. A plain checkout cannot create a hard link (git stores none), but a script or you can. (`.env` is different: `up` and `rm` refuse a hard-linked `.env`, on Unix only. `init` likewise refuses to write `.sail-worktree.json` through a symbolic link, or through a hard link on Unix.)
- To replace a `compose` link, or a hard link that `rm` does not detect, with a real copy, follow "Replacing a linked `compose` file" below.
- A port is considered free only if it can be bound on all interfaces and on `127.0.0.1` (a permission error on `127.0.0.1` is ignored only on macOS, which does not let an unprivileged user bind a privileged port there although Docker can; a `127.0.0.1` that does not exist at all is also treated as free). Ports below 1024 can be assigned on macOS, but are skipped on Linux for an unprivileged user (the search then continues from 1024). On Windows `O_NOFOLLOW` is not available, so only the symlink check applies.
- Ports in a main worktree's own `.env` are recorded in the registry (under `mains`) when `up` or `env` runs in one of its linked worktrees or `check` runs in its project directory (or below it). `up` never assigns them, and moves a worktree off such a port (it prints `(was N, ...)`). The value is read as compose reads it: an inline comment (` # ...`) is ignored, and an empty value means the compose default. A repository where neither has run is not known, so run `check` once in the project directory of each repository you use only in its main worktree.
- Port assignments are stored in `os.UserConfigDir()/sail-worktree/registry.json` (macOS: `~/Library/Application Support/sail-worktree/registry.json`). The file is replaced atomically, so a reader never sees half of it. It may be a symbolic link (the link is kept when it is saved), but it must lead to a regular file of at most 16 MiB; anything else (a FIFO, a device, a directory, a larger file) is an error for every command that reads the registry until you fix or remove it.
- Several `up` commands (and `env`, `rm`, `check` and `prune`) can run at the same time: while one reads the registry, chooses ports, writes `.env` and saves, the others wait on a lock file, `registry.json.lock` next to the registry (they print `waiting for another sail-worktree run ...` after a second). The lock is released before `sail up` starts and is not held while `rm` runs docker. `ps`, `ports` and `status` never take it; a `check` that waits too long for it reports without recording anything. If a run was killed and left the lock behind, the next run removes it once it is 60 seconds old; before that, and only if no sail-worktree is running, you can delete the file yourself (the error message names it). A run killed at the very moment it removes a lock can also leave a `registry.json.lock.claim-*` file; that lock is then not removed automatically, so delete the lock file as the error message says (the claim file can be deleted too). A run that is suspended for over a minute while it holds the lock (a sleeping laptop, for example) can lose it to the next run. Do not run an older sail-worktree (v0.8.1 or earlier) at the same time as this one: those versions take the lock differently or not at all, so two runs could again update the registry at once. What remains is a short window between saving the ports and the containers binding them, in which another program can still take a port.
- `vendor/bin/sail` must exist in the project directory for `up` and `stop` (run `composer install` first); `env` does not need it.
- sail-worktree removes `COMPOSE_*`, `SAIL_FILES` and the port variables from the environment only for its own runs of sail and docker compose; a command you run with `vendor/bin/sail` directly (such as `vendor/bin/sail artisan migrate`) gets the shell's values. A worktree's `.env` does not set `COMPOSE_FILE`, `COMPOSE_ENV_FILES` or `SAIL_FILES` (`up` refuses them), so an exported one makes docker compose read other compose or env files. Sail sources `.env.$APP_ENV` instead of `.env` when `APP_ENV` is set in the shell and that file exists; if it does not set `COMPOSE_PROJECT_NAME` or a port variable, an exported one wins over the value `up` wrote in `.env`, and sail addresses another compose project or port. So do not export these variables in a shell where you run `vendor/bin/sail` in a worktree, or unset them first.
- `up`, `env` and `stop` do not run on native Windows (a Windows build of sail-worktree, run from PowerShell, `cmd.exe` or Git Bash): they stop with an error before they read or write anything. Laravel Sail supports Windows only through WSL2. On Windows, `vendor/bin/sail` would start Composer's `vendor\bin\sail.bat`, which runs `bash` through `cmd.exe`: `cmd.exe` looks for `bash` in the project directory before `PATH`, so a `bash.exe`, `bash.cmd` or the like there would run on your computer, and in the `bash` of Git Bash, MSYS2 or Cygwin Sail's script stops at its operating system check anyway. `env` runs no Sail but is refused as well, because the ports it would record go into the registry of Windows, which `up` inside WSL2 does not read. Install the Linux build inside WSL2 and run it there; its registry is the one of that Linux system (`~/.config/sail-worktree`), not the one of Windows. `rm` (which runs `docker compose` itself, not Sail), `init`, `ps`, `ports`, `status`, `check` and `prune` still run on Windows.
- Before `up` was refused on native Windows, it wrote a worktree record into the Windows registry (and `.env`) before Sail failed. Such a record is not released in the usual way: `up` inside WSL2 uses the registry of that Linux system and another project name (WSL2 sees the worktree under another path, such as `/mnt/c/...`), so it does not touch the Windows registry; `prune` keeps the record, because the directory exists; and `rm` on Windows refuses once `.env` holds the name `up` wrote inside WSL2 (do not change that name to make it run: `rm` also runs `docker compose down -v`, which removes that project's volumes). Run `rm` inside WSL2 for the project there, and `rm --registry-only` on Windows in the worktree to release the old Windows record: it runs no docker and works whatever name `.env` holds. (While `.env` still has the name the older version wrote on Windows, plain `rm` on Windows also releases it, and runs `docker compose down -v` for that name, which removes that project's volumes.) If `rm --registry-only` cannot run there (for example when the checked-out branch no longer has the project at that path), release the record by hand: make sure no sail-worktree runs and no `registry.json.lock` is left next to the registry, back up `%APPDATA%\sail-worktree\registry.json`, then delete the worktree's key (its project directory, which JSON writes with doubled backslashes, such as `"C:\\Users\\me\\app-feat"`; `ps` on Windows shows the path) from `"worktrees"`, and remove the same path from the `"worktrees"` list of its main worktree's record under `"mains"`. Keep the file valid JSON (mind the commas): a broken file stops every command until it is fixed. Containers that an older version may have created under the Windows name are listed by `docker compose ls -a`.
- On Windows, a path in the registry is only used if it starts with a drive letter (`C:\...`; a mapped network drive such as `Z:\...` is fine). A UNC or device path (`\\server\share\...`, `\\?\...`) is never looked at, because looking at it can make Windows connect to that server and send your credentials. Neither is a drive-letter path that goes through a symbolic link or junction to such a path. So if you run a project from a UNC path (possible from PowerShell), `rm` and `status` work there (`status` finds its own record), but `ps` and `ports` treat its record as invalid (only counted in a note, or `stale` with `--all`), `check` warns about it and `prune` offers to remove it (its ports are then not reserved until `check` in its project directory records it again, which only a main worktree's record gets, since `up` does not run on native Windows); map a drive letter instead. Paths git reports for the directory you run in are your own and are used as they are. With `--all`, `ps` and `ports` do not run git in the other repositories of the registry on Windows, because git itself would look at paths from their metadata: those entries (of directories that exist) show as `unattributed`, without worktree name, branch or docker state. On other systems they run `git worktree list` there (git reads that metadata, which has no UNC paths there; see the next note for automounted paths) and use only the worktree paths that pass the rule for registry keys.
- On macOS and Linux, a path in the registry is only checked as a string (absolute and clean). A path under an automounted network location (such as `/net/host/...` or an autofs map), or one that goes through a symbolic link to such a location, is followed when a command looks at it (`check`, `prune`, `ps`, `ports`, `status`, and `up` and `rm` when they update the registry), which can mount that share; a path on a network share that is mounted already is read over the network. The same holds for the paths git reads from another repository's metadata with `--all`. This is the counterpart of the Windows rule above, but it is not enforced: a Unix path does not show whether it is on the network, and a check that compares the disk of each part of the path would only see the mount after it has happened, while it would refuse usual setups (`/tmp` on macOS, a separate `/home`, a project on an external disk). Such a path gets into the registry only from a project you ran there, a hand edit or a link you created; edit the registry by hand to remove such a record (`prune` removes it only once the directory is gone).
- With git before 2.36 (which has no `git worktree list -z`; Ubuntu 22.04 ships 2.34), `ps --all` and `ports --all` do not list the other repositories of the registry: after the first refusal git is not run there again, and their entries (of directories that exist) show as `unattributed`, as on Windows. The repository you run in is still listed, in the older line format, so a worktree path there that contains a newline can be misread, and every listing of it runs git twice (first with `-z`, then without), which with a slow repository configuration can take two timeouts. Git 2.36 or later has none of these limits.
- Error messages show control characters (except newlines, which they use for layout), format characters (such as bidirectional overrides) and invalid bytes escaped, so a crafted directory name cannot send escape sequences to your terminal (a newline in a path can still start a line of its own).

### Replacing a linked `compose` file

Use this when `compose` is a symbolic link that resolves outside the project directory (`rm` refuses it) or a hard link to a file outside it (`rm` does not detect it). A symbolic link to a regular file inside the project directory already passes `rm`'s check, so you do not need these steps for it. Copying straight over the link would also change the file it points to, so these steps copy to a new name and move the copy over the link.

Run them in one Unix shell, from the project directory (where `.sail-worktree.json` or `artisan` is). They were tried on macOS in sh and zsh, not on Linux or Windows.

Before step 1, shut down containers, editors and file watchers that write in the worktree.

1. Put the value of `compose` from `.sail-worktree.json` (or the name of the detected compose file) in a variable, quoted: `f='compose.yaml'`. If the value contains a quote (`'`) or a backslash, do not use these steps (the quoted variable would break). Write it without `..`: `rm` and the shell resolve `..` differently when a link is in the path. For `docs/../compose.yaml`, first change `compose` to a path without `..`, such as `compose.yaml`.
2. Run `ls -ldL -- "$f"`. It must start with `-` (a regular file), as in `-rw-r--r-- 1 you staff ... compose.yaml`. If it starts with anything else, or `ls` fails, stop: replace the link with a regular file inside the project directory, or set `compose` to such a file.
3. Run `readlink -- "$f"`: it shows where a symbolic link points (a hard link prints nothing). The copy brings that content into the worktree, so stop if you do not want it there.
4. If `compose` is in a subdirectory, run `ls -ld` on each directory in the path, without a trailing slash (for `docs/sub/compose.yaml`: `ls -ld -- docs docs/sub`). `ls -ldL` follows links, so only this shows a link in the path. Each must start with `d`; on anything else, or an `ls` error, stop and fix that link first.
5. Run `[ ! -e "$f.new" ] && [ ! -L "$f.new" ] && cp -- "$f" "$f.new" && mv -- "$f.new" "$f" || echo "not replaced: $f" >&2`. `$f.new` is a temporary name that must not exist, not even as a link. If it prints `not replaced`, nothing was replaced: look at `$f.new` (it was there already, or it is a copy that was not moved), remove it with `rm -- "$f.new"` or move it away if it is yours, and run the line again.
6. Check the result, because no message does not prove it worked. `ls -l -- "$f"` must start with `-`, and its link count (the number after the permissions) must be 1; a hard link that is still there shows 2 or more. `ls -l` does not show whether a directory in the path is a link: for a file in a subdirectory, check the directories again as in step 4.
7. Check that relative `include:`, `extends:` and `env_file:` paths still point where you mean, because `rm` does not check them (see the limits above). The copy is a new file: its mode is the source's under your umask and it has no ACLs or extended attributes, so set them again if you need them.

Your checks and the copy are not one step, so a process writing in the worktree at that moment can still make step 5 write outside it (a link planted as `$f.new`, or a directory in the path swapped for a link). Shutting down the processes first lowers this risk but does not remove it: other tools, git operations and other users can still write there. An outside file overwritten that way leaves no trace in these checks.

## Upgrading

### v0.9.0

**Check before you upgrade.** These can need action:

- **A `.sail-worktree.json` that is now refused.** `up`, `stop` and `rm` fail on it, `status` reports a problem and `check` warns, when its `port_vars` has:
  - a `name` that is not a shell variable name, or a `default` that is missing or outside 1 to 65535 (before, `up` could write other lines into `.env` or assign port 1);
  - a `name` listed twice (in any case);
  - a `name` with a meaning of its own, such as `PATH`, `COMPOSE_FILE`, `DOCKER_HOST`, `HTTP_PROXY`, `SSH_AUTH_SOCK`, `BUILDKIT_PROGRESS` or `SAIL_SHARE_TOKEN` (see [the file](#the-sail-worktreejson-file)).

  Only a hand-written file can list such a name, except `SAIL_SHARE_SERVER_PORT` when the compose file maps `${SAIL_SHARE_SERVER_PORT:-...}` to a host port: `init` of v0.8.1 or earlier wrote it into the file (then `up`, `stop` and `rm` fail), and without the file `up` and `init` now refuse to run (`stop` and `rm` still work). Other `DOCKER_*` and `COMPOSE_*` variables such as `DOCKER_WEB_PORT` keep working as in v0.8.1. Fix the entry by hand, or run `init`, which replaces the file with what it detects; for a reserved name, rename the variable in the compose file.
- **Scripts that read `ps --json` or `ports --json`.** Main worktree records now appear in the same array (first in `ps`), so a script that expects only worktrees should keep only the objects with `"kind": "worktree"`. In `ports PORT --json`, the row of a port nothing records has `"kind": "none"` and `"state": "-"` (before, `state` was empty). In `ports --json`, `host` can also be `"invalid"`, and in both `state` can also be `"replaced"` (a main worktree record that another record replaced) or `"not-project"` (a main worktree record of a directory that is not a project; a value added to `state`). The other fields keep their names and meanings.
- **Do not run v0.8.1 or earlier at the same time as this version.** v0.8.0 and v0.8.1 break a stale lock by renaming it and remove locks by path, and earlier versions take no lock, so two runs could update the registry at once; the new lock protection works only between runs of this version. The older versions also do not have the Windows path rules below. See the lock note in the [Notes](#notes).
- **An older version drops `mains`.** `registry.json` has a new `mains` section with the main worktrees' ports (`worktrees` is unchanged). An older version that saves the registry (its `up` or `rm`) drops it, and until the next `up` or `check` records it again, the main worktrees' ports are not kept free.
- **Windows projects run from a UNC path** (or from a drive-letter path that goes through a symbolic link or junction to one). `ps` and `ports` treat their registry records as invalid (`rm` and `status` still work there, and the records still keep their ports free); map a drive letter instead. `check` warns about such a record and `prune` offers to remove it, but removing the record of a project that is still in use frees its ports in the registry until `check` in its project directory records it again (only a main worktree's record; `up` does not run on native Windows). These rules cover the paths in the registry only; see the [Notes](#notes) for their limits.
- **Worktrees whose names have no ASCII letter or digit** get the project name `wt-<hash>` instead of `-<hash>`, which compose refused. Such a worktree could not start, so nothing is lost; run `up` once before `rm` or `stop` so that `.env` gets the new name. Other names are unchanged.

**Changed behaviour.**

- `up` records the main worktree's ports and no longer assigns them to a worktree. A worktree whose port a recorded main worktree (of any repository) uses gets another port on its next `up`, which prints `APP_PORT=82 (was 81, ...)`.
- `rm` also removes shell variables with the names of the port variables from the environment of `docker compose` (as `stop` does for `sail`), so a shell value no longer replaces the one in `.env` while compose reads the compose file.
- `ps` and `ports` also list main worktree records (first in `ps`), and `ports` counts them in `CONFLICT`. `status` reports a port that a main worktree record also holds, and warns about a port variable that the worktree's `.env` sets on more than one line.
- `up` and `rm` refuse a `.env` larger than 1 MiB, and so does `up` for the main worktree's `.env` or `.env.example` it copies, as `status` and the main worktree's record already did; before, they read it. `stop` now warns that it did not check a `.env` that is larger, a link or not a regular file, and the messages about such a file name the cause.
- `up` no longer copies the main worktree's `.env.example` when its `.env` is a symbolic link to a missing file: it stops before it writes anything and names the link. Before, it created the worktree's `.env` from `.env.example` without a word.
- `init` refuses arguments: `init --help` (or `-h`) prints the usage, and any other argument is an error, also next to `--help` (`init --help --bogus`). Before, `init` ignored them and rewrote `.sail-worktree.json`.
- Every command except `version` accepts `-h`/`--help` and only prints the usage (see [Usage](#usage)). For `up` and `stop` only `-h`/`--help` as the first argument counts; before, `up --help` and `stop -h` were passed to sail. For the other commands `-h`/`--help` next to another argument is an error.
- On Windows, a registry path that is not a drive-letter path (a UNC or device path), or that goes through a link to one, is not used, so `ps` and `ports` treat its record as invalid; and with `--all` they do not run git in other repositories, whose entries show as `unattributed`. These rules cover the paths in the registry only; see the [Notes](#notes) for their limits.
- On native Windows, `up` and `stop` refuse to run and say to run sail-worktree inside WSL2 (see the [Notes](#notes)); the hints of `status` and `check` that point to `up` say so too. Before, `up` wrote `.env` and the registry and then failed in Sail, and a `bash` in the project directory could run.
- On native Windows, `rm` no longer points to `up` when it refuses, and no longer shows the manual `docker compose -p ... down -v` command when the name in `.env` does not match (it is most likely the one `up` wrote inside WSL2). Instead they point to `rm --registry-only` for a worktree record that an older version's `up` wrote into the Windows registry (see the [Notes](#notes)).
- On native Windows, `check`'s fix for a worktree and a warning of `status` also say how to release a worktree record that an older version's `up` wrote into the Windows registry (`up` inside WSL2 does not release it): `rm --registry-only` on Windows. `status` shows that warning only when its registry has such a record of the worktree (one that `rm --registry-only` would release).

**New.**

- Command `check` (see [`check`](#sail-worktree-check)): it records the main worktree of the project you run it in and reports ports used more than once across all repositories.
- Command `prune` (see [`prune`](#sail-worktree-prune--y)): it removes the registry records of directories that no longer exist and the main worktree records that a move left behind, which `check` warns about; before, the registry had to be edited by hand.
- A `kind` field in the `--json` output of `ps` and `ports` (`worktree`, `main`, or `none`; see above for scripts).
- `rm --registry-only` (see [`rm`](#4-sail-worktree-rm---registry-only--y)): it releases only the worktree's registry record, without docker.

### v0.8.0

- New read-only commands `ps`, `ports` and `status` (see [Inspecting worktrees](#inspecting-worktrees)). Nothing changes for the existing commands' options or output.
- `up` and `rm` now take a lock while they update the port registry, so several `up` commands can run at the same time without choosing the same port or dropping each other's entry. While they run, a file `registry.json.lock` exists next to `registry.json`; a run that is killed can leave it behind, and the next run removes it once it is 60 seconds old (see the [Notes](#notes)). The old advice not to run several `up` commands at the same time no longer applies.
- `registry.json` is now replaced atomically instead of being rewritten in place, so a reader never sees a half-written file. The format is unchanged and nothing needs to be migrated. If `registry.json` is a symbolic link, the link is kept and its target is replaced; a hard link is broken.

### v0.7.0

- `.sail-worktree.json` is optional: without it, `up`, `stop` and `rm` detect the compose file and the port variables on every run in a directory with `artisan` and a compose file. Projects that have the file behave as before.
- `init` needs `artisan` next to the compose file: it no longer writes into a directory that has only a compose file (such as `.devcontainer/`). It may print "updated" and replaces hand edits in an existing file.
- Port detection only takes host port mappings (`'${APP_PORT:-80}:80'`) with a default between 1 and 65535, so `init` no longer lists `environment:` entries such as `DB_PORT=${DB_PORT:-3306}`.
- Without the file, ports follow the compose file of the branch checked out in the worktree: a variable that disappears is released on the next `up`.
- `up` checks `vendor/bin/sail` before it writes `.env` or the registry, and prints "created .env" after writing it.
- In the main worktree, "cannot run in the main worktree" now comes before a configuration error, and the not-found error no longer says to run `init`.

### Earlier versions

- Laravel projects in a subdirectory of the repository are supported (see [Project directory](#project-directory)). Projects at the worktree root are unaffected: same project directory, project name and port assignments.
- `init` writes `.sail-worktree.json` next to the nearest compose file from the current directory upwards; it used to write at the worktree root always. Running it in a subdirectory that has its own compose file (such as `.devcontainer/`) therefore writes there (changed in v0.7.0: it now needs `artisan` there).
- `up`, `stop` and `rm` use the nearest `.sail-worktree.json`. A directory with its own committed `.sail-worktree.json` (outside `vendor` and `node_modules`) becomes the project, with its own `.env` and `vendor/bin/sail`, and gets a different project name: the containers of a project at the root are left alone, and `rm` run in that directory removes only that directory's own project (it refuses when that directory has no `.env` from `up`, or one whose name does not match).
- When `init` looks for the compose file, a name that exists but is not a regular file (such as a directory named `compose.yaml`) is now an error instead of being accepted, and `init` refuses a `.sail-worktree.json` that is a link or not a regular file.
- `rm` checks the compose file against the project directory, so for a project in a subdirectory a link to a compose file elsewhere in the worktree is refused.
- `init` prints the created path quoted (`created "<path>"`), and error messages show control characters escaped.
- The worktree path is now resolved through symlinks (for example `/tmp` → `/private/tmp` on macOS), and the project name contains a hash of that path. If you ran `up` through a symlinked path with an older version, the name changes: `up` writes the new name and leaves the old containers and volumes behind, and `rm` refuses with "does not match". Remove the old project by hand (`docker compose -p <old name> down -v`) or put the old name back in `.env`. The ports are kept, though: the port registry is migrated automatically, and entries recorded under a symlinked path are merged into the real path on the next `up`, so the worktree keeps its previous ports (an entry that already exists for the real path wins; entries for paths that no longer exist are left alone). `rm` also releases such alias entries along with the real one, but it only runs once the name matches.
- An existing `SESSION_COOKIE` in a worktree `.env` is overwritten on the next `up`, so you are logged out of that worktree once.
- `up` now appends the worktree's `APP_URL` to `SANCTUM_STATEFUL_DOMAINS` when `.env` sets it (see `up` above), and keeps the brackets of an IPv6 host when it rewrites `APP_URL` (`http://[::1]` used to become the invalid `http://::1:<port>`).
- For `up` and `rm`, a symlinked or hard-linked `.env` is now an error. `up` also rejects `COMPOSE_FILE`, `COMPOSE_ENV_FILES` and `SAIL_FILES` lines in `.env` (also ones copied from the main worktree), and `rm` additionally rejects `COMPOSE_PROFILES` (`up` accepts it). Replace the link with a real file, or delete the line. `stop` no longer refuses these; it only warns.

## Development

```sh
go vet ./...
go test ./...
```

Please write code comments, error messages, commit messages and pull request descriptions in English. Commit subjects follow `feat:`, `fix:`, `refactor:`, `docs:`, `ci:` and `test:` prefixes; the release notes are grouped by them.
