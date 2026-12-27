#!/bin/sh
# Validates the files for running aktenfuchs without touching a cluster.
# Needs docker compose, kustomize, promtool, python3 with PyYAML. Uses
# kubeconform too, if it is installed.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
monitoring=deploy/kubernetes/components/monitoring

echo "== compose"
POSTGRES_PASSWORD=x DB_OWNER_PASSWORD=x DB_LOGIN_PASSWORD=x AKTENFUCHS_SECRET_KEY=x \
  docker compose --env-file /dev/null --profile office config -q
docker compose -f deploy/compose/demo.yaml config -q
docker compose -f deploy/compose/dev.yaml config -q

echo "== kubernetes"
kustomize build deploy/kubernetes/base > "$tmp/base.yaml"
kustomize build deploy/kubernetes/example > "$tmp/example.yaml"
if command -v kubeconform > /dev/null; then
  # Custom resources have no built-in schema.
  kubeconform -strict -summary -skip Cluster,ServiceMonitor,PrometheusRule \
    "$tmp/base.yaml" "$tmp/example.yaml" deploy/kubernetes/example/secrets.example.yaml
fi

echo "== metrics, alerts, dashboards"
if [ -d deploy/dashboards ]; then
  mkdir "$tmp/dashboards"
  go run ./deploy/dashboards -out "$tmp/dashboards"
  diff -r "$tmp/dashboards" "$monitoring/dashboards" || { echo "run make dashboards"; exit 1; }
fi
python3 - "$monitoring" "$tmp" <<'PY'
import json, pathlib, re, sys, yaml

src, tmp = map(pathlib.Path, sys.argv[1:])
groups = yaml.safe_load((src / "rules.yaml").read_text())["spec"]
(tmp / "rules.yml").write_text(yaml.safe_dump(groups))
(tmp / "rules.test.yaml").write_text((src / "rules.test.yaml").read_text())


def queries_of(board):
    """All queries, also those of panels in rows and of variables."""
    panels = list(board["panels"])
    for p in panels:
        panels += p.get("panels", [])
        yield from (t["expr"] for t in p.get("targets", []) if "expr" in t)
    for v in board.get("templating", {}).get("list", []):
        q = v.get("definition") or v.get("query") or ""
        q = q.get("query", "") if isinstance(q, dict) else q
        if v.get("type") == "query" and (m := re.fullmatch(r"label_values\((.*),\s*\w+\)", q, re.S)):
            yield m[1]


# Dashboard queries become recording rules, so that promtool parses them.
files = sorted((src / "dashboards").glob("*.json")) or [src / "dashboard.json"]
queries = [q for f in files for q in queries_of(json.loads(f.read_text()))]
docs = pathlib.Path("docs/metrics.md").read_text()
for block in re.findall(r"```promql\n(.*?)```", docs, re.S):
    queries += [line for line in block.splitlines() if line and not line.startswith("#")]
ranges = re.compile(r"\$(?:__rate_interval|__interval|__range)\b|\$\{(?:__rate_interval|__interval|__range)\}")
rules = [{"record": f"dashboard:q{i}", "expr": ranges.sub("5m", q)} for i, q in enumerate(queries)]
(tmp / "dashboard.yml").write_text(yaml.safe_dump({"groups": [{"name": "dashboard", "rules": rules}]}))

# Every metric used here must be defined in the code and listed in the docs.
code = "".join(f.read_text() for f in sorted(pathlib.Path("internal/metrics").glob("*.go")) if not f.name.endswith("_test.go"))
defined = {"aktenfuchs_" + m for m in re.findall(r'\b(?:counter|gauge|histogram|summary|desc)\("(\w+)"', code)}
text = " ".join(queries + [r["expr"] for g in groups["groups"] for r in g["rules"]])
used = {re.sub(r"_(bucket|sum|count)$", "", m) for m in re.findall(r"\baktenfuchs_\w+", text)}
listed = set(re.findall(r"^\| `(aktenfuchs_\w+)`", docs, re.M))
problems = [f"unknown metric in alerts or dashboards: {m}" for m in sorted(used - defined)]
problems += [f"not in docs/metrics.md: {m}" for m in sorted(defined - listed)]
problems += [f"docs/metrics.md lists an unknown metric: {m}" for m in sorted(listed - defined)]
print(f"{len(defined)} metrics defined, {len(used)} used, {len(files)} dashboards, {len(queries)} queries")
sys.exit("\n".join(problems) or None)
PY
promtool check rules "$tmp/rules.yml" "$tmp/dashboard.yml"
promtool test rules "$tmp/rules.test.yaml"
echo "all good"
