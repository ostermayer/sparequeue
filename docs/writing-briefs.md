# Briefs

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Scope

Describe one question, the relevant files and the evidence you want. Give a stopping point. The model can read one committed revision. It cannot inspect your working tree, run tests or apply edits. Include any comparison or test output that the model needs and that the worker may see.

The brief must contain nonblank text and fit in 256 KiB. Pass a file name or use `-` for standard input. Keep secrets and personal data out of both the brief and the revision.

## Review

```sh
sq add queue-check . HEAD - <<'BRIEF'
Check how the queue preserves a saved answer across a restart.
Follow the data from the model reply to the next claim.
For each problem, give a file, a line, the sequence of events,
the expected result and one test that would catch it.
List the files you checked even if you find no problem.
BRIEF
```

The hub checks that each finding names an existing line. It expects a severity, title, details, evidence and suggestion. The model must make enough distinct successful read-tool calls and list checked places before it can finish. A well-formed report can still be wrong.

## Task

```sh
echo 'Draft a three-item checklist for reviewing a release note.' |
  sq add --kind task checklist -
sq wait checklist
```

For a task with code, use `sq add --kind task checklist-code . HEAD brief.md`. Request a single answer in a format you can check. The model must submit it through `finish`.

## Verification

Read `sq show NAME`. Check each claim yourself or use a stronger model and verify its evidence. Mark findings individually. Keep a short note explaining the decision. A failed job can still have useful findings. Look at the reason before retrying.
