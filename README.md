# Zettel

Zettel is a workspace app for [Claude Code](https://claude.com/claude-code)
agents, fronted by Emacs. Each workspace is a git worktree with an agent session
of its own. A service on your machine runs the sessions, keeps their history,
and lands finished work through a merge queue.

## Install

Zettel runs on macOS, and on Linux with parts untested on real hardware.

```bash
git clone https://github.com/dwcoates/Zettel.git && cd Zettel && bin/zettel-install
```

The installer adds what is missing: Zettel's own build of Emacs, the toolchains,
the services, and the `zettel` command. Everything it installs and stores is in
one directory, named by `ZETTEL_HOME`. `bin/zettel-install check` reports what is
missing and changes nothing. `bin/zettel-install uninstall` removes what it
installed.

## Documentation

- [`docs/user/USER-GUIDE.md`](docs/user/USER-GUIDE.md): how to use and configure Zettel.
- [`AGENTS.md`](AGENTS.md): the rules for working on it.
- [`docs/developer/`](docs/developer/): how its subsystems behave.

## License

MIT. See [`LICENSE`](LICENSE).
