# Worker Power

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Settings

Run `sq worker power` to see the current supply and settings. Change one or more values with `sq worker power on_battery=continue min_battery=50`. The local worker saves them in the `worker` object of [config.json](configuration.md) and applies them at once.

| Setting | Default | Choices |
|---|---|---|
| `on_battery` | `ask` | `ask`, `pause`, `continue` |
| `on_power` | `resume` | `resume`, `ask`, `wait` |
| `start_on_battery` | `ask` | `ask`, `no`, `yes` |
| `min_battery` | 40 | 10 to 100 percent |
| `ask_seconds` | 60 | 1 to 86400 seconds |

## Behavior

| Event | Local action |
|---|---|
| Start on battery | Apply `start_on_battery`. In a terminal, answer `On battery (81%). Work anyway? [y/N]` with `y` to continue. |
| Power loss | Ignore changes shorter than five seconds. Then apply `on_battery`. |
| Power return | Apply `on_power` only if the worker was waiting because of the battery. Work already in progress continues. |
| Battery at or below the minimum | Pause even after Continue. The older `mains_power_only` setting also prevents work on battery. |
| Unknown supply | Assume battery on a laptop. Pause if the charge is unknown. A desktop without a battery never asks. |
| No listener or no reply | Pause at once without a listener. Otherwise pause at the deadline. |
| Sleep | Check the supply again before accepting a request. |

An answer lasts until the supply changes. Choose Always Continue or Always Pause to save the corresponding setting. In the terminal use `sq worker answer ID continue`, `pause`, `always-continue` or `always-pause` with the ID from `sq worker power`. The hub cannot answer or change these settings.

A manual pause holds until you choose **Resume** or run `sq resume`. Resume also gives permission to work on battery until the supply changes. The minimum charge, unknown charge and `mains_power_only` rules still apply.

During work the worker requests a sleep inhibitor with `systemd-inhibit` on a Linux desktop or `caffeinate` on macOS. Linux reads the lowest charge of the system batteries in `/sys/class/power_supply` and ignores devices such as mice. macOS reads `pmset`.

A pause stops the request, unloads the model and releases the sleep inhibitor. The worker keeps its link open. If a session has made progress, the hub reserves the job for that worker and model. The original worker can resume its session; another worker can take it during the reservation only with a matching model pin, which lets it reuse that conversation. Use `sq workers models NAME MODEL` to set a [pool worker's pins](pool.md).

The reservation ends when the job makes progress again or fails, the worker changes models, becomes inactive or leaves the pool, the connection stays down for five minutes, or a connected pause lasts 30 minutes. Another worker or model can then start a fresh session if the job allows it; a job with a requested model still waits for that model. See [Watch Protocol](watch.md).
