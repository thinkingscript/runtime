#!/usr/bin/env think
---
permissions:
  exec: [think, thought]
---
Test another thought. The first argument is the thought's script, the second
is a folder of cases.

Each case is a set of files that share a name:

- `NAME.args`: the arguments, one per line (optional)
- `NAME.in`: what to pipe in (optional)
- `NAME.out`: the exact output expected, or
- `NAME.expect`: a plain-language description of a good output

For each case, run the thought with
`exec.run("think", ["--unattended", script, ...args], {stdin, timeout: 300000})`.
A case passes when the exit code is 0 and stdout equals `NAME.out`, or, for
`NAME.expect`, when `agent.ask` says the output fits the description. Ask it to
answer only "pass" or "fail: <reason>".

When a case fails, get the run's transcript with
`exec.run("thought", ["log", NAME_OF_THOUGHT])`, work out in one sentence what
went wrong, and run the thought again with
`["--unattended", "--resume", thatSentence, script, ...args]` so it corrects
itself. Check the case once more after that and don't retry further.

Print one line per case: `ok NAME`, `fixed NAME`, or `FAIL NAME: reason`. Exit
with code 1 if any case still fails.
