# How to choose a tool

The best tool is the one that keeps what you need and costs least where it runs. This page has the method that
`agent-peace choose` prints, and what was measured on one laptop, as starting points. Your machine and your task
may say something else: repeat the comparison there.

## The method

It is the same for a language, a bundler, a browser, an editor or a container engine:

1. **What must be kept.** What you would miss, in one line ("sign in once").
2. **Where time and memory really go.** `agent-peace measure -- COMMAND`, not a guess.
3. **Alternatives**, always including using nothing new and what is already installed. A setting of the system
   first (systemd, cgroups), then a program that exists, then a new one.
4. **How often it runs.** 25 ms matter in a command called hundreds of times a day, not in one called twice.
5. **The same small task with each one, here.** `agent-peace compare "A" "B"`.
6. **What is lost and what can break**: maintenance, licence, what production uses, going back.

Keep the result as a short file in `~/.config/agent-peace/decisions/`. With a line such as
`Versions: go 1.27.5, node 26.15.1`, `choose` reminds you to look again when those versions change.

## Starting points

| Case | Start with | Why |
|---|---|---|
| A limit, a schedule, a restart | systemd, cgroups | Linux already does it at no extra cost |
| Service, command called often, tool to share | Go | One file, starts at once, little memory |
| Resident program where every MB counts, or many copies at once | Rust | Less memory than Go |
| Gluing commands, under 50 lines | Bash | Nothing to install |
| One-off work on data | Python | It has the libraries |
| Web pages, extensions of a JavaScript program | TypeScript | It is what they accept |
| JavaScript run very often | try Bun | Starts sooner; check that your packages work with it |
| Same as production, isolation, a database for tests | a container | That is what it is for |
| One program of your own on your laptop | no container | Each start costs a quarter of a second more |

In a project that exists, its own language wins. Do not rewrite a tool that works only for its language.

Compare things that replace each other. Vite is not an alternative to Go or Node: it builds web pages and runs on
Node, so its rivals are Bun's bundler or esbuild.

## Measured

2026-12-29, 16 cores and 15 GB of RAM, Linux 7.4.0, other programs open. go 1.27.5, node 26.15.1, bun 1.5.0,
python 3.14.10, esbuild 0.28.2, docker 29.10.2. Differences of 1 or 2 ms mean nothing.

**Starting and printing one word** (15 runs)

| | Time | Memory |
|---|---|---|
| Go | 2.3 ms | under 13 MB |
| Bun | 4.5 ms | 14 MB |
| Python | 9.5 ms | under 13 MB |
| Node | 24 ms | 45 MB |

**Node or Bun**: sorting, serialising and hashing 200,000 records, same result (5 runs)

| | Time | Memory |
|---|---|---|
| Node | 111 ms | 111 MB |
| Bun | 61 ms | 67 MB |

**Vite or Bun**: bundling 300 small React components, minified (5 runs)

| | Time | Memory | JavaScript |
|---|---|---|---|
| Vite | 219 ms | 246 MB | 247 KB |
| esbuild | 68 ms | 65 MB | 260 KB |
| Bun | 24 ms | 30 MB | 228 KB |

Vite also has a development server, plugins and splitting by page, which the others give in part or not at all.
On a project this small the difference is a fifth of a second per build: it is no reason to change by itself.

**With Docker or without**, images already downloaded (10 runs)

| | Without | In a container |
|---|---|---|
| Starting a small Go program | 2.3 ms | 263 ms |
| The Node task above | 114 ms | 379 ms |

The work itself takes the same CPU; what costs is creating the container, once per start. For a service that stays
on, that start does not matter. What stays is the engine: 297 MB with 6 containers on this laptop.

**A small web server at rest** (20 s, nobody asking)

| | CPU | Memory |
|---|---|---|
| Go | nothing measurable | 6 to 8 MB |
| Bun | 0.2 % of a core | 22 MB |
| Node | nothing measurable | 17 MB |

Node's memory at rest is low because other Node programs were open and share its files; alone it takes more. Under
load, or with your libraries, the order can change.

**The same work in five languages**: going through about 600 processes and adding up their memory

| | Once | CPU per pass | At rest | Program |
|---|---|---|---|---|
| C | 6.2 ms | 4.8 ms | 0.2 MB | 14 KB |
| Rust | 5.8 ms | 6.6 ms | 0.5 MB | 306 KB |
| Go | 7.1 ms | 7.2 ms | 6.3 MB | 1.6 MB |
| Python | 24.2 ms | 7.4 ms | 4.4 MB | needs Python |
| Node | 49.5 ms | 9.2 ms | 30.7 MB | needs Node |

C, Rust and Go tie on speed here, because the kernel does most of the work. More than the language matters the way:
looking every second costs about 0.7 % of a core in any of them; waiting for the kernel to tell costs almost nothing.

## How it is measured

- Time and CPU come from the kernel. Several runs give the median. Commands take turns (A B A B).
- Memory is the highest seen: all the processes together, sampled, or the largest one as the kernel saw it. Below what
  agent-peace itself takes, a very short program is only known to be "under" that.
- Containers the command starts are added, sampled. What the engine does by itself, such as `docker build`, is not
  counted, and nor are the files a container shares: so its memory is not ranked against a program outside.
- A difference under 10 %, or times that overlap, is called a tie.
