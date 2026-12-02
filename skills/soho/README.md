# soho

A small team of coding agents in Herdr. You lead and plan in your session. Workers research, write code, review or inspect. They never commit, push, or open pull requests.

*soho* stands for **SO**ftware **HO**use: a small software house of role agents run from your panel. The skill was called `herdr-agents` before.

Use it inside Herdr when the work is more than a couple of files: a feature, a survey of several files or another repository, a UI change, or a review before push. A one-file fix you can do yourself does not need the team.

## What you see

Herdr Core opens each worker in its own child terminal. In the legacy Herdr TUI, the default preset counts these worker panels separately from your own.

- **4 worker panels (recommended).** Three builders and one reviewer.
- **3 worker panels.** Two builders and one reviewer.
- **2 worker panels.** One builder and one reviewer.

Flex mode can open a temporary reviewer when the review lane is full.

You can watch any panel or close one. Closing a panel stops that agent. The first time, nothing opens until you agree, and you are asked how many agents to open and which assistant each job should use. Before anything is written, you are shown a summary of exactly what changes in which file, and you confirm it. A choice can be saved for this project, for all your projects, or for this session only.

## Quota

Each assistant spends the quota of its own account. One of them hitting a limit does not spend the others. You are then asked whether to switch assistant, wait, do that slice yourself, or pause.

## How to stop

Say so in your panel. To stop one agent, close its panel or name it. To stop the team, say so; panels this team opened are closed, and yours stays.

## Commands for humans

The native `soho` binary needs Herdr and the external agent CLIs you select. The CLI and optional plugin are implemented in Go; Node.js, Bun and Bash are not project dependencies. The binary embeds the skill resources and can publish a verified bundle in its explicit user cache. Read-only mode only reuses an existing bundle. See the repository README for verified binary installation and source builds.

- `explain` — what is happening, in plain text. When nothing is running, what the team is and how to start.
- `roster` — the agents this team opened, and whether each report is ready.
- `doctor` — checks that Herdr, the assistants, and the project config look usable. It changes nothing unless you pass `--fix`.

`spawn`, `dispatch`, and `setup` are for the agent leading the team.
