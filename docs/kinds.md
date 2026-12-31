# Job Kinds

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Built-in Kinds

| Kind | Code | Result | Marks |
|---|---|---|---|
| `review` | Required | Findings and checked places | `real` or `wrong` per finding |
| `task` | Optional | One text | `good` or `bad` for the latest text |

Each built-in kind offers `read`, `grep`, `find` and `ls` when the job has code. Without a repository and revision the model gets no file tools. The hub automatically supplies the reporting tools for the selected result.

## Custom Kind

Save this as `CONFIG/kinds/summary.json` beside [config.json](configuration.md), in its `kinds` subdirectory. Keep the directory private.

```json
{
  "name": "summary",
  "instructions": "Summarize the public interface. Name the files that support each point.",
  "tools": ["find", "read"],
  "needs_code": true,
  "result": "text"
}
```

```sh
sq kinds
echo 'Explain the configuration options in 200 words.' |
  sq add --kind summary outline . HEAD -
sq wait outline
sq mark outline good "Checked against the source"
```

## Rules

- Match `name` to the file stem. Use a valid job name. Built-in names take precedence.
- Keep the file within 64 KiB. Use one JSON object with known fields.
- Give nonempty `instructions`. The model receives these before the job brief.
- Pick only existing file tools. A kind that needs code must include at least one.
- Use `findings` only with `needs_code` set to true. A finding needs a file and a line.
- Use `text` for one answer up to 200,000 bytes.

The definition cannot register a command, a path, an address, another tool or a higher limit. The hub checks calls against the saved kind even if the model requests a different tool. Changes to a definition affect future submissions only. A retry uses the saved copy.
