"""Additional diagnostics, fixed after observing saturation on the first suite."""
from collections import defaultdict
from random import Random

from build_skill_transfer import ROOT, write_suite


def cases():
    rng = Random(1607)
    changes, live, pending = [], {}, set()
    for seq in range(1, 191):
        zone, gate = rng.choice("EFG"), f"g{rng.randint(1, 13):02}"
        op = rng.choice(["open", "open", "open+inspect", "inspect", "close", "close"])
        actor = rng.choice(["robot", "staff"])
        changes.append((seq, zone, gate, op, actor))
    blocks = [(z, g) for z in "EFG" for g in rng.sample([f"g{i:02}" for i in range(1, 14)], 2)]
    # A combined operation begins an inspected cycle. It must not disappear
    # under the exclusion rule for a robot's standalone open.
    checks = [("E", "g14", "open", "staff"), ("E", "g14", "open+inspect", "robot"),
              ("E", "g15", "open", "staff"), ("E", "g15", "open", "robot"),
              ("F", "g15", "open", "staff"), ("F", "g15", "inspect", "staff")]
    for zone, gate, op, actor in checks:
        changes.append((len(changes) + 1, zone, gate, op, actor))
    for seq, zone, gate, op, actor in changes:
        key = zone, gate
        if op == "close":
            pending.discard(key)
            live.pop(key, None)
        elif op == "inspect":
            if key in live:
                pending.discard(key)
        elif op == "open+inspect":
            live[key] = seq
            pending.discard(key)
        elif actor == "staff":
            pending.add(key)
            live[key] = seq
    yield ("gate-inspection", "按 seq 数值升序处理 events.csv。每个 zone+gate 初始关闭。仅忽略 actor=robot 且 op 完全等于 open 的行。"
           "open 开始新一轮未检查的开放，重复 open 也重置开放序号和检查状态。open+inspect 同时开放并设为已检查。"
           "inspect 只对已开放的门标为已检查，close 关闭并清空状态。最终排除 blocked.csv 中的 zone+gate，"
           "只列仍开放且未检查的门，按本轮开放序号升序，格式 zone:gate:序号。",
           {"events": ("seq zone gate op actor", changes), "blocked": ("zone gate", blocks)},
           [f"{z}:{g}:{live[z, g]}" for z, g in sorted(pending.difference(blocks), key=live.get)],
           """with valid as (select *,row_number() over(partition by zone,gate order by seq desc) n
              from events where not (actor='robot' and op='open'))
              select zone,gate,seq from valid v where n=1 and op='open' and not exists
              (select 1 from blocked b where b.zone=v.zone and b.gate=v.gate) order by seq""")

    bills, credits, ledger = [], [], defaultdict(list)
    for shop in "KLM":
        for invoice in range(1, 16):
            for version in sorted(rng.sample([1, 2, 3, 10, 11, 12], rng.randint(2, 4))):
                day = rng.randint(1, 30)
                state = rng.choice(["paid", "paid", "paid", "void"])
                gross = rng.randint(30, 99)
                bills.append((shop, invoice, version, day, state, gross))
            for rev in sorted(rng.sample([1, 2, 8, 9, 10], rng.randint(2, 3))):
                team = rng.choice(["east", "north", "west"])
                credit = rng.randint(5, 47)
                credits.append((shop, invoice, rev, team, credit))
    final = {}
    for shop, inv, _, day, state, gross in bills:
        if day <= 20:
            final[shop, inv] = state, gross
    adjustments = {(s, i): (team, c) for s, i, _, team, c in credits}
    for key, (state, gross) in final.items():
        team, credit = adjustments[key]
        if state == "paid" and gross - credit >= 15:
            ledger[team].append(gross - credit)
    yield ("billing-revisions", "Reconcile bills.csv with credits.csv by (shop, invoice). Keep only bills dated through day 20 "
           "inclusive, then select the greatest numeric version for each key, regardless of day order. Discard the selected "
           "bill unless paid. Use the highest numeric rev from credits for that same key, across all credits. Net equals "
           "gross minus credit. Keep net of at least 15. For each nonempty team from the chosen credits, return "
           "team:invoice_count:total_net sorted by team ascending.",
           {"bills": ("shop invoice version day state gross", bills),
            "credits": ("shop invoice rev team credit", credits)},
           [f"{k}:{len(v)}:{sum(v)}" for k, v in sorted(ledger.items())],
           """with b as (select *,row_number() over(partition by shop,invoice order by version desc) n
              from bills where day<=20),
              c as (select *,row_number() over(partition by shop,invoice order by rev desc) m from credits)
              select team,count(*),sum(gross-credit) from b join c using(shop,invoice)
              where n=1 and m=1 and state='paid' and gross-credit>=15 group by team order by team""")


def build(root):
    write_suite(root, "skill-stress", cases())


if __name__ == "__main__":
    build(ROOT)
