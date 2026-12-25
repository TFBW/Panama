# Collecting metrics

Panama describes itself in the OpenMetrics text format. It sends metrics to nobody; something has to come and get them. Section 10 of the [specification](SPEC.md) lists them.

## Recommended: collect locally, then push

Run a small agent on the same machine as Panama. It reads the metrics from localhost, and pushes them to wherever you keep metrics.

```
 +---------- Panama's machine ----------+        +--------------+
 |  Panama :8482  <--reads--  agent  ---|-push-->|   storage    |---> graphs, alerts
 +--------------------------------------+        +--------------+
```

- **The metrics port stays on localhost.** That matters, because it asks nobody who they are, and the metrics name every channel, subscription and account on the server.
- **Only outgoing connections are needed.** Storage does not have to reach Panama's network, or know that Panama exists.
- **Little is lost when the network fails.** A good agent keeps what it could not send, and sends it later.

### With VictoriaMetrics

[vmagent](https://docs.victoriametrics.com/victoriametrics/vmagent/) does this. [panama-scrape.yaml](../examples/panama-scrape.yaml) tells it what to collect:

    vmagent -promscrape.config=panama-scrape.yaml \
      -remoteWrite.url=https://metrics.example.com/api/v1/write \
      -remoteWrite.tmpDataPath=/var/lib/vmagent

**Change `instance` in that file.** Every Panama is `127.0.0.1:8482` to its own agent, so without a name of its own, each one's metrics are mixed up with the others'.

`vmalert` reads [prometheus-rules.yaml](../examples/prometheus-rules.yaml). It works 30 seconds behind by default (`-rule.evalDelay`), so allow for that when you test it.

### With something else

The same arrangement works with any agent that reads Prometheus's format and pushes what it finds: Prometheus itself in agent mode, Grafana Alloy, or the OpenTelemetry Collector. Only vmagent has been tested with Panama.

## Collecting from another machine

If you already have a Prometheus that collects from everywhere, it can collect from Panama too. Set `metrics: listen:` in `panama.yaml` to an address that it can reach, and use a firewall to make sure that nothing else can. Or let it read one group's metrics from the management port, at `/v1/{group}/-/metrics`, where it must sign in.

## Alerts

[prometheus-rules.yaml](../examples/prometheus-rules.yaml) needs no thresholds for lateness, because each channel and publisher already says what is normal.

**If metrics are pushed, silence is ambiguous.** When Panama stops, the agent reports `up` as 0. When its whole machine stops, so does the agent, and nothing reports anything. `PanamaVanished` watches for that. If you write rules of your own, remember that a rule about a metric that is not there does not fire.

**Free space looks alarming, and is not.** Panama keeps files for as long as there is room, so a healthy server runs with its disk filled up to `free_space_floor_percent`. What matters is how much of that it can still reclaim, which is what `PanamaMustLoseFiles` and `PanamaDiskFull` watch.

## What was tested

On 25 December 2026, with vmagent, single-node VictoriaMetrics and vmalert v1.159.0, built from source:

| Test | Result |
|---|---|
| Every metric collected and pushed | All arrived |
| Storage stopped for 8 seconds, then started | The samples from that time arrived afterwards |
| Panama killed | `PanamaDown` noticed, and cleared when it was back |
| Panama and vmagent both killed | `up` was not 0 but absent; `PanamaVanished` noticed |

Each rule was also evaluated by Prometheus's own engine, on made-up data, and fired only for the case it is for.
