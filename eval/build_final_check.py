"""Fresh fixtures for post-review checks. Reuse the previous task grammar."""
from build_stability import build, ROOT

TRAIN = "final-check"
SEALED = "final-audit"
CASES = [
    ("module-builds", "module", "arch", "result", "failed", "passed"),
    ("snapshot-sync", "snapshot", "node", "state", "missing", "ready"),
    ("health-probes", "service", "zone", "status", "down", "up"),
    ("test-shards", "test", "shard", "outcome", "error", "ok"),
    ("compile-runs", "package", "target", "result", "failed", "done"),
    ("queue-delivery", "queue", "worker", "status", "blocked", "green"),
    ("push-events", "branch", "mirror", "state", "stalled", "sent"),
    ("instance-checks", "instance", "site", "health", "offline", "online"),
]


def generate(root=ROOT):
    build(root, train=TRAIN, sealed=SEALED, cases=CASES, offset=200)


if __name__ == "__main__":
    generate()
