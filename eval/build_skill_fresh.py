"""New, pre-registered transfer tasks. SQL checks independent Python labels."""
from collections import defaultdict
from random import Random

from build_skill_transfer import ROOT, write_suite


def cases():
    rng = Random(1701)
    # First valid occurrence, with eligibility changing over time.
    events, live, first = [], set(), {}
    for tick in range(1, 151):
        hall, unit = rng.choice("AB"), rng.randint(1, 10)
        action = rng.choice(["arm", "arm", "mute", "alarm", "alarm", "alarm", "test"])
        events.append((tick, hall, unit, action))
        key = hall, unit
        if action == "arm":
            live.add(key)
        elif action == "mute":
            live.discard(key)
        elif action == "alarm" and key in live and tick >= 41:
            first.setdefault(key, tick)
    yield ("alarm-window", "按 tick 数值升序处理 sensors.csv。每个 hall+unit 初始静音，arm 开启，mute 静音，"
           "test 无作用。在 tick 不小于 41 的 alarm 中，每台只报第一次当时处于开启状态的 alarm。"
           "41 前的状态变化仍有效，事后静音不追溯。仅列有结果的设备，按 alarm 的 tick 升序输出 hall:unit:tick。",
           {"sensors": ("tick hall unit action", events)},
           [f"{h}:{u}:{t}" for (h, u), t in sorted(first.items(), key=lambda x: x[1])],
           """select hall,unit,min(tick) from sensors a where tick>=41 and action='alarm' and 'arm'=
              (select action from sensors b where b.hall=a.hall and b.unit=a.unit and b.tick<a.tick
              and b.action in ('arm','mute') order by tick desc limit 1)
              group by hall,unit order by min(tick)""")

    # Many-to-one as-of join, retaining repeated contributions.
    shifts, trips, active, charges = [], [], {}, defaultdict(list)
    for tick in range(1, 151):
        van = rng.randint(1, 10)
        if rng.randrange(3) == 0:
            depot = rng.choice(["east", "north", "west", "off"])
            shifts.append((tick, van, depot))
            active[van] = depot
        else:
            paid, km = rng.choice(["yes", "yes", "no"]), rng.randint(5, 37)
            trips.append((tick, van, paid, km))
            if paid == "yes" and km >= 17 and active.get(van, "off") != "off":
                charges[active[van]].append(km)
    yield ("fleet-shifts", "Use shifts.csv and trips.csv. For every paid=yes trip of at least 17 km, find that van's "
           "most recent shift strictly before the trip by numeric tick. Skip if absent or off. Count all eligible trips "
           "including repeats. For each nonempty depot in ascending name order, give depot:trip_count:total_km.",
           {"shifts": ("tick van depot", shifts), "trips": ("tick van paid km", trips)},
           [f"{d}:{len(v)}:{sum(v)}" for d, v in sorted(charges.items())],
           """with assigned as (select km,(select depot from shifts s where s.van=t.van and s.tick<t.tick
              order by tick desc limit 1) d from trips t where paid='yes' and km>=17)
              select d,count(*),sum(km) from assigned where d!='off' group by d order by d""")

    # A time cut, version selection and a separate override with a composite key.
    lots, waived, qualified = [], [], defaultdict(list)
    for plant in "RST":
        for batch in range(1, 15):
            chosen = None
            for ver in sorted(rng.sample([1, 2, 3, 9, 10, 12], rng.randint(2, 4))):
                day = rng.randint(1, 20)
                grade = rng.choice(["pass", "pass", "hold", "fail"])
                grams = rng.randint(12, 84)
                lots.append((plant, batch, ver, day, grade, grams))
                if day <= 15:
                    chosen = grade, grams
            if rng.randrange(3) == 0:
                waived.append((plant, batch))
            if chosen and (chosen[0] == "pass" or (chosen[0] == "hold" and (plant, batch) in waived)):
                qualified[plant].append(chosen[1])
    yield ("sample-waivers", "读取 tests.csv，先去掉 day 大于 15 的行，再对每个 plant+batch 只取数值 ver 最大的一次检验。"
           "若该次 grade 是 pass 则合格，hold 则仅当同一 plant+batch 在 waivers.csv 中时合格，fail 一律不合格。"
           "按 plant 升序输出有合格批次的工厂，每项 plant:合格批次数:合格批次grams之和。",
           {"tests": ("plant batch ver day grade grams", lots), "waivers": ("plant batch", waived)},
           [f"{k}:{len(v)}:{sum(v)}" for k, v in sorted(qualified.items())],
           """with eligible as (select * from tests a where day<=15 and not exists
              (select 1 from tests b where b.day<=15 and a.plant=b.plant and a.batch=b.batch and b.ver>a.ver))
              select plant,count(*),sum(grams) from eligible left join waivers w using(plant,batch)
              where grade='pass' or (grade='hold' and w.batch is not null) group by plant order by plant""")

    # Keep only the last unfinished cycle. Composite actions must remain atomic.
    reviews, pending = [], {}
    for seq in range(1, 166):
        project, doc = rng.choice("XYZ"), rng.randint(1, 10)
        op = rng.choice(["submit", "submit", "approve", "approve+submit", "withdraw", "note"])
        source = rng.choice(["bot", "user"])
        reviews.append((seq, project, doc, op, source))
        key = project, doc
        if op == "submit":
            pending.setdefault(key, seq)
        elif op == "approve+submit":
            pending[key] = seq
        elif op == "approve" or (op == "withdraw" and source == "user"):
            pending.pop(key, None)
    yield ("document-reopen", "Process reviews.csv in ascending numeric seq. Each (project, doc) starts idle. "
           "submit starts a pending review only when idle. approve and withdraw return to idle. Ignore only bot "
           "withdrawals. approve+submit always starts a new pending review at its own seq, even when idle. "
           "note does nothing. List each still pending review as project:doc:start_seq by increasing start_seq.",
           {"reviews": ("seq project doc op source", reviews)},
           [f"{k}:{d}:{s}" for (k, d), s in sorted(pending.items(), key=lambda p: p[1])],
           """select project,doc,min(seq) from reviews a where op in ('submit','approve+submit') and not exists
              (select 1 from reviews b where b.project=a.project and b.doc=a.doc and b.seq>a.seq
              and (b.op in ('approve','approve+submit') or (b.op='withdraw' and b.source='user')))
              group by project,doc order by min(seq)""")


def build(root):
    write_suite(root, "skill-fresh", cases())


if __name__ == "__main__":
    build(ROOT)
