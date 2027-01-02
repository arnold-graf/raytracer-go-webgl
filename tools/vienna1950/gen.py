# Writes scenes/vienna-1950/blocks.toml: python3 tools/vienna1950/gen.py
# The streets of the compressed first district. Streets are centre lines with a
# width, squares are convex outlines; both get lined with houses from the facade kit
# (scenes/objects/facades/house.toml), in styles that differ by quarter(). Whatever
# Everything is set on the ground of index.toml ([[terrain]]) by follow_terrain. What
# stays open behind a front is filled, so there is no way out but the streets.
# +x is west, +z is north, metres; the landmarks' own files stand on SOLID.
import math, os, random
R = random.Random(1950)
# name: (width, points, lowest and highest eaves, share of ruins)
STREETS = {
 'Ring':            (18, [(-78,-17),(172,-17)], (17,21), .22),
 'Kaerntner':       (10, [(47,-10),(45,30),(48,64),(53,100)], (17,21), .15),
 'Operngasse':      (6,  [(99,-10),(99,48)], (16,20), .2),
 'Philharmoniker':  (7,  [(46,48),(106,48)], (17,21), .1),
 'Augustiner':      (7,  [(98,52),(108,56),(114,61)], (16,19), .1),
 'Kohlmarkt':       (9,  [(125,76),(127,96),(124,118)], (17,21), .05),
 'Graben':          (17, [(70,129),(98,126),(132,123)], (18,22), .05),
 'Dorotheer':       (4,  [(88,68),(84,82),(91,98),(87,120)], (14,18), .15),
 'Weihburg':        (4.5,[(47,62),(30,57),(14,64),(-5,61)], (11.6,13.2), .2),
 'Himmelpfort':     (4,  [(46,26),(28,23),(8,30),(-15,33),(-34,37),(-56,34)], (11.6,13.2), .25),
 'Ballgasse':       (2.8,[(-19,50),(-23,43),(-15,34),(-18,24),(-9,15),(-13,4),(-10,-10)], (11.6,13.2), .15),
 'Annagasse':       (3.2,[(46,9),(30,11),(18,6),(6,12)], (11.6,13.2), .4),
 'Singer':          (4.5,[(-10,70),(-5,80),(-13,90),(-10,99)], (11.6,13.2), .15),
 'Blutgasse':       (2.6,[(-25,67),(-37,69),(-43,77),(-37,86),(-43,99)], (11.6,13.2), .2),
 'Seiler':          (6,  [(-56,-10),(-60,14),(-56,34),(-62,58),(-58,84),(-44,104)], (14,17), .4),
 'Tuchlauben':      (6,  [(108,130),(103,150),(97,172)], (14,18), .3),
 'Rotenturm':       (7,  [(54,156),(58,172),(51,194),(50,218)], (14,18), .4),
 'Rotgasse':        (5,  [(57,181),(69,181)], (14,17), .5),
 'Juden':           (3.5,[(84,196),(79,207),(83,218)], (11.6,14), .5),
 'Fleischmarkt':    (5,  [(54,187),(30,183),(6,189),(-22,184)], (12,15), .35),
 'Griechen':        (2.8,[(-30,154),(-34,168),(-22,176),(-27,190),(-18,201),(-22,218)], (11.6,13.2), .25),
 'Kai':             (12, [(-58,221),(128,221)], (14,18), .6),
}
def rect(x0, z0, x1, z1): return [(x0,z0),(x1,z0),(x1,z1),(x0,z1)]
def circle(x, z, r, n=14): return [(x+r*math.cos(2*math.pi*i/n), z+r*math.sin(2*math.pi*i/n)) for i in range(n)]
SQUARES = {
 'Stephansplatz':    (rect(-48,96,72,160), (16,20), .25),
 'Albertinaplatz':   (rect(78,48,100,70), (16,20), .6),       # the Philipphof stood here
 'Michaelerplatz':   (circle(126,62,17), (16,19), 0),
 'Burghof':          (rect(114,-9,138,17), (16,19), .2),
 'Franziskanerplatz':(rect(-27,48,-3,72), (11.6,13.2), 0),
 'Hoher Markt':      (rect(67,170,113,198), (12,17), .85),
}
# Open ground the blocks keep clear of but do not line.
OPEN = [rect(-130,-70,190,-25), rect(-130,227,190,300), rect(123,15,129,48)]
def turned(x, z, w, d, deg):
    a = math.radians(deg); u = (math.cos(a), -math.sin(a)); n = (math.sin(a), math.cos(a))
    return [(x+u[0]*i*w/2+n[0]*j*d/2, z+u[1]*i*w/2+n[1]*j*d/2) for i,j in ((-1,-1),(1,-1),(1,1),(-1,1))]
# Footprints of what has a file of its own.
SOLID = [rect(51.3,-8,95.8,43), rect(103,17,122.9,46), rect(129.1,17,149,46),
         rect(-51,47.5,-27,62.5), rect(-14.2,38.8,-3.8,48),
         turned(138.8,75.6,17,10,-135), turned(112.6,75.9,15,10,135)]
def sector(x, z):
    if z > 163: return 'french'
    if x < -47: return 'russian'
    if (x > 62 and z > 72) or x > 102: return 'american'
    return 'british'
TINT = dict(french=(.36,.38,.44), russian=(.43,.35,.32), american=(.42,.42,.40), british=(.43,.40,.33))

def seg(a, b, w, grow=0):
    """a street's stretch as a convex outline, lengthened at both ends"""
    l = math.dist(a, b); u = ((b[0]-a[0])/l, (b[1]-a[1])/l); n = (-u[1], u[0]); e = grow
    return [(a[0]-u[0]*e-n[0]*w/2, a[1]-u[1]*e-n[1]*w/2), (b[0]+u[0]*e-n[0]*w/2, b[1]+u[1]*e-n[1]*w/2),
            (b[0]+u[0]*e+n[0]*w/2, b[1]+u[1]*e+n[1]*w/2), (a[0]-u[0]*e+n[0]*w/2, a[1]-u[1]*e+n[1]*w/2)]
FREE = []
for w, ps, *_ in STREETS.values():
    FREE += [seg(a, b, w) for a, b in zip(ps, ps[1:])]
    FREE += [circle(x, z, w/2/math.cos(math.pi/12), 12) for x, z in ps[1:-1]]
FREE += [s[0] for s in SQUARES.values()] + OPEN
def hits(p, q, slack=.03):
    """whether two convex outlines overlap by more than slack"""
    for poly in (p, q):
        for i in range(len(poly)):
            (x0,z0),(x1,z1) = poly[i], poly[(i+1)%len(poly)]; l = math.hypot(x1-x0, z1-z0) or 1
            nx, nz = (z1-z0)/l, -(x1-x0)/l
            a = [x*nx+z*nz for x,z in p]; b = [x*nx+z*nz for x,z in q]
            if min(a) > max(b)-slack or min(b) > max(a)-slack: return False
    return True
box = lambda p: (min(x for x,_ in p), min(z for _,z in p), max(x for x,_ in p), max(z for _,z in p))
FB = [(f, box(f)) for f in FREE+SOLID]
def clear(p):
    b = box(p)
    near = lambda c: c[0] < b[2] and b[0] < c[2] and c[1] < b[3] and b[1] < c[3]
    if any(near(c) and hits(p, r, .35) for r, c in RUINS): return False   # nothing grows into a ruin
    return not any(near(c) and hits(p, f) for f, c in FB)

f3 = lambda v: f'{round(v,3):g}'
# --- street lamps, stronger where the street is wide
LAMPS = []; lampo = []
def lamp(x, z, b, r): # the lantern's flame is twice as bright as its number says
    LAMPS.append((x, z)); lampo.append(f'[[include]]\nfile = "../objects/gas-lantern.toml"\nat = [{f3(x)}, 0, {f3(z)}]\ntransform_origin = [0, 0, 0]\nfollow_terrain = true\nprops = {{ brightness = {f3(b/2)}, range = {f3(r)} }}\n')
for name, (w, ps, *_) in STREETS.items():
    gap = 26 if w > 9 else 19; t = gap/2; side = 1
    for a, b in zip(ps, ps[1:]):
        l = math.dist(a, b); u = ((b[0]-a[0])/l, (b[1]-a[1])/l)
        while t < l:
            side = -side; s = side*(w/2-(2.6 if w >= 9 else 1.65 if w >= 6 else .45)); x, z = a[0]+u[0]*t-u[1]*s, a[1]+u[1]*t+u[0]*s; t += gap
            lamp(x, z, .9 if w < 6 else min(2.4, .25*w), 15 if w < 6 else min(28, 11+w))
        t -= l
for name, step in (('Stephansplatz', 24), ('Albertinaplatz', 14), ('Michaelerplatz', 99), ('Franziskanerplatz', 99), ('Burghof', 12)):
    ps = SQUARES[name][0]; cx = sum(x for x,_ in ps)/len(ps); cz = sum(z for _,z in ps)/len(ps)
    if step == 99: ps = [(cx+(x-cx), cz+(z-cz)) for x, z in (rect(cx-11, cz-11, cx+11, cz+11))]; step = 30; 
    for a, b in zip(ps, ps[1:]+ps[:1]):
        l = math.dist(a, b); n = max(1, round(l/step))
        for i in range(n):
            x, z = (a[q]+(b[q]-a[q])*(i+(.5 if step != 30 else .12))/n for q in (0, 1)); k = 1-2.6/max(1, math.dist((x,z),(cx,cz)))
            lamp(cx+(x-cx)*k, cz+(z-cz)*k, 1.2 if step == 30 else 2.0, 27)
def inside(p, x, z):
    s = [(b[0]-a[0])*(z-a[1])-(b[1]-a[1])*(x-a[0]) for a, b in zip(p, p[1:]+p[:1])]
    return all(v >= -1e-6 for v in s) or all(v <= 1e-6 for v in s)
o = []; HOUSES = []; RUINS = []; PLAN = []; kit = plain = ways = climbs = 0
def put(x, y, z, w, h, d, deg, alb, extra=''):
    o.append(f'[[box]]\nmaterial = "diffuse"\nalbedo = [{", ".join(f3(c) for c in alb)}]\npos = [{f3(x)}, {f3(y)}, {f3(z)}]\nanchor = [0.5, 0, 0.5]\nsize = [{f3(w)}, {f3(h)}, {f3(d)}]\n'
             + (f'rotate_y = {f3(deg)}\n' if abs(deg) > .01 else '') + extra)
def house(px, pz, n, w, d, hs, ruin, street=0):
    """px, pz: middle of the front; n: the way from the street into the house"""
    deg = math.degrees(math.atan2(n[0], n[1])); u = (math.cos(math.radians(deg)), -math.sin(math.radians(deg)))
    cx, cz = px+n[0]*d/2, pz+n[1]*d/2; t = TINT[sector(cx, cz)]; k = R.uniform(.82, 1.12); alb = [c*k for c in t]
    me = turned(cx, cz, w, d, deg); HOUSES.append(me)
    if ruin:
        RUINS.append((me, box(me)))
        o.append(f'[[include]]\nfile = "objects/ruin.toml"\nat = [{f3(px)}, 0, {f3(pz)}]\ntransform_origin = [0, 0, 0]\nfollow_terrain = true\nrotate_y = {f3(deg)}\nprops = {{ width = {f3(w)}, depth = {f3(d)}, seed = {R.randrange(1,90)}, plaster = [{", ".join(f3(c) for c in alb)}] }}\n')
        return 1
    h = R.choice([11.6, 12, 12.4, 12.8]) if hs[1] < 13.3 else round(R.uniform(*hs), 1)
    for _ in range(int((h-1.5)/3.5)*max(1, int(w/3.1))): R.random()   # keeps the plan as it was drawn first
    PLAN.append((px, pz, n, u, deg, w, d, h, street, me)); o.append(PLAN[-1])   # built when all stand, see below
    return 1
# --- fronts: what stands where, and how one gets along it
Q = random.Random(50); last = (.44,.39,.31)   # and the wall colour a narrow filler takes from its neighbour
OLD, RINGS, SMART, EAST, NORTH, GREEK = (
    dict(altwien=4, baroque=4, biedermeier=2), dict(historicist=6, jugendstil=2, sachlich=2),
    dict(jugendstil=5, historicist=3, baroque=2), dict(biedermeier=5, historicist=3, baroque=2),
    dict(sachlich=4, historicist=3, biedermeier=3), dict(altwien=4, biedermeier=3, jugendstil=2, baroque=1))
def quarter(x, z):
    """the styles of a part of town, with their shares"""
    if z > 163: return GREEK if x < 42 else NORTH          # by the canal: old Greek quarter; rebuilt market
    if x > 62 and z > 72: return SMART                     # Graben, Kohlmarkt
    if z < 0 or x > 40: return RINGS                       # the Ring, Kaerntner Strasse, the Opera
    if x < -47: return EAST                                # Seilerstaette
    return OLD                                             # between St Stephen's and the Franciscans
WALLS = dict(baroque=[(.58,.44,.23),(.56,.40,.32),(.52,.50,.40)], biedermeier=[(.52,.54,.44),(.56,.52,.42),(.48,.51,.53)],
    historicist=[(.50,.43,.33),(.47,.45,.41),(.53,.45,.36)], jugendstil=[(.62,.60,.53),(.50,.54,.47),(.58,.54,.44)],
    altwien=[(.58,.54,.46),(.54,.47,.37),(.50,.50,.45)], sachlich=[(.53,.52,.48),(.47,.46,.43),(.55,.49,.40)])
ACC = [(.28,.12,.10),(.14,.30,.24),(.18,.25,.33),(.32,.20,.10),(.20,.26,.17)]
def choose(d): return Q.choices(list(d), list(d.values()))[0]
def exposed(x, z): return any(inside(f, x, z) for f in FREE)
def front(px, pz, n, u, deg, w, d, h, street, me):
    global kit, ways, climbs, last
    kit += 1; q = quarter(px, pz); a = choose(q); bays = max(1, round(w/3)); st = max(2, min(6, round((h-4.2)/3.5)))
    styles = [a]*st; ground = crown = a
    if Q.random() < .3:                                    # rebuilt: other storeys on old walls
        k = Q.randrange(1, st); styles[k:] = [choose(q)]*(st-k); crown = styles[-1]
        if Q.random() < .5: ground = choose(q)
    slim = w < 3.2 or d < 4
    if slim and crown == 'altwien' or crown == 'sachlich' and d < 8: crown = 'biedermeier'
    near_ = [(s, t) for s, t in (((x-px)*u[0]+(z-pz)*u[1], -(x-px)*n[0]-(z-pz)*n[1]) for x, z in LAMPS) if abs(s) < w/2+.4 and -.2 < t < 2.5]
    reach = 1.1 if street >= 4 else .8
    low = [s for s, t in near_ if t < reach+.4]            # a lamp that a balcony would run into
    p = dict(width=w, depth=d, bays=bays, storeys=st, ground=ground, **{f's{i+1}': s for i, s in enumerate(styles)}, crown=crown,
             ground_h=4.2, storey_h=3.5, plinth=1.5, shrink=0, door=Q.randrange(bays), shop=int(Q.random() < (.65 if street >= 6 else .15)), balcony_d=reach)
    if low: p['balcony_skip'] = max(0, min(bays-1, int((low[0]/w+.5)*bays)))
    yard = turned(px-n[0]*1.6, pz-n[1]*1.6, w+1.6, 3.1, deg); yb = box(yard)
    stair = -70 < px < 125 and pz < 205 and math.dist((px, pz), (126, 62)) > 32 and w >= 9 and street >= 6 and not low and not near_ and Q.random() < .6 \
        and not any(c[0] < yb[2] and yb[0] < c[2] and c[1] < yb[3] and yb[1] < c[3] and hits(yard, q) for q, c in HB if q is not me)
    for i in range(st):
        share = (.62, .5, .4, .3, .2, .2)[i]; walk = False
        if stair and i < 2: p[f'b{i+1}'] = 4; walk = True
        elif Q.random() < share:
            b = Q.choice((1, 2, 3, 3, 4, 4)); b = 3 if b == 4 and i == 0 and low else b
            p[f'b{i+1}'] = b; walk = True
        if not (i == 0 and low) and not (stair and i < 2) and Q.random() < (.25 if walk else .55): p[f'ledge{i+1}'] = .5; walk = True
        ways += walk
    if stair: p['stairs'] = Q.choice((1, 2)) if st > 2 else 1; climbs += 1
    p['balcony_bay'] = Q.randrange(bays)
    if w < 3.2: p.update(door=-1, shop=0)
    if bays > 2 and styles[0] == 'altwien' and not any(p.get(f'b{i+1}') or p.get(f'ledge{i+1}') for i in range(st)): p['oriel'] = Q.randrange(bays)
    for k, e in (('left', -1), ('right', 1)):              # street corners: the front goes round
        if d >= 4 and any(exposed(px+u[0]*e*(w/2+.5)+n[0]*d*t, pz+u[1]*e*(w/2+.5)+n[1]*d*t) for t in (.3, .6)): p[k] = 1
    if crown == 'altwien' and w < 9.5 and d > 6 and Q.random() < .5: p['gable'] = True
    if d < 5: p['dormers'] = 0
    else: p['dormers'] = max(1, bays-Q.choice((1, 2)))
    p['chimneys'] = 0 if d < 5 else 1 if w < 8 else 2
    k = Q.uniform(.74, .95); wl = last = [c*k for c in Q.choice(WALLS[a])]
    p.update(lit=round(Q.uniform(.03, .14), 2), seed=Q.randrange(1, 900), wall=wl, wall_ground=[c*.8 for c in wl], accent=Q.choice(ACC))
    fmt = lambda v: str(v).lower() if isinstance(v, bool) else f'"{v}"' if isinstance(v, str) else '['+', '.join(f3(c) for c in v)+']' if isinstance(v, (list, tuple)) else f3(v)
    o.append(f'[[include]]\nfile = "../objects/facades/house.toml"\ntransform_origin = [0, 0, 0]\nfollow_terrain = true\nat = [{f3(px)}, 0, {f3(pz)}]\nrotate_y = {f3(deg)}\nprops = {{ '+', '.join(f'{k} = {fmt(v)}' for k, v in p.items())+' }\n')
def ruins(a, b, n, share):
    """the bombed houses along a..b; they go first, the standing ones fit in between"""
    l = math.dist(a, b); u = ((b[0]-a[0])/l, (b[1]-a[1])/l); t = R.uniform(0, 4)
    while t < l-7:
        if R.random() > 1.6*share: t += 9; continue
        for w, d in ((R.choice([10.5,12,14]), 13), (9, 11), (8, 8)):
            m = (a[0]+u[0]*(t+w/2), a[1]+u[1]*(t+w/2))
            p = turned(m[0]+n[0]*d/2, m[1]+n[1]*d/2, w, d, math.degrees(math.atan2(n[0], n[1])))
            if clear(p): house(*m, n, w, d, (0, 20), True); t += w; break
        else: t += 1.5
def line(a, b, n, hs, over, street):
    """houses along a..b, which faces against n"""
    l = math.dist(a, b); u = ((b[0]-a[0])/l, (b[1]-a[1])/l); t = -over; row = []
    fits = lambda t, w, d: clear(turned(a[0]+u[0]*(t+w/2)+n[0]*d/2, a[1]+u[1]*(t+w/2)+n[1]*d/2, w, d, math.degrees(math.atan2(n[0], n[1]))))
    while t < l+over-.5:
        for w in (R.choice([9,10.5,12,14]), 8, 6, 4, 2.5, 1.5, .8):
            for d in (13, 11, 9, 8, 6, 4.5, 3, 2, 1.2, .6, .4):
                if fits(t, w, d): break
            else: continue
            if d < 4 and w > 4: continue
            row.append((t, w, d)); t += w; break
        else: t += .4
    i = 0
    while i < len(row):                                    # a narrow rest joins the house beside it
        best = None
        if row[i][1] < 3.2:
            for j in (i-1, i+1):
                if not 0 <= j < len(row): continue
                (t0, w0, d0), (t1, w1, d1) = sorted((row[i], row[j])); big = max(row[i], row[j], key=lambda r: r[1])[2]
                if t1-t0-w0 > .01 or w0+w1 > 17: continue
                d = next((d for d in (13, 11, 9, 8, 6, 4.5, 3, 2, 1.2, .6, .4) if d <= max(d0, d1) and d >= .45*big and fits(t0, w0+w1, d)), 0)
                if d and (not best or d > best[1][2]): best = (min(i, j), (t0, w0+w1, d))
        if best: row[best[0]:best[0]+2] = [best[1]]; i = max(0, best[0]-1)
        else: i += 1
    for t, w, d in row: house(a[0]+u[0]*(t+w/2), a[1]+u[1]*(t+w/2), n, w, d, hs, False, street)
for w, ps, _, share in STREETS.values():
    for a, b in zip(ps, ps[1:]):
        l = math.dist(a, b)
        for s in (1, -1):
            m = (-(b[1]-a[1])/l*s, (b[0]-a[0])/l*s); ruins(*[(q[0]+m[0]*w/2, q[1]+m[1]*w/2) for q in (a, b)], m, share)
for ps, _, share in SQUARES.values():
    for a, b in zip(ps, ps[1:]+ps[:1]):
        l = math.dist(a, b); ruins(a, b, ((b[1]-a[1])/l, -(b[0]-a[0])/l), share)
for name, (w, ps, hs, _) in STREETS.items():
    o.append(f'# ==== {name}')
    for a, b in zip(ps, ps[1:]):
        l = math.dist(a, b); n = (-(b[1]-a[1])/l, (b[0]-a[0])/l)
        for s in (1, -1):
            m = (n[0]*s, n[1]*s); e = [(q[0]+m[0]*w/2, q[1]+m[1]*w/2) for q in (a, b)]
            line(*e, m, hs, w*.35, w)
for name, (ps, hs, _) in SQUARES.items():
    o.append(f'# ==== {name}')
    for a, b in zip(ps, ps[1:]+ps[:1]):
        l = math.dist(a, b); line(a, b, ((b[1]-a[1])/l, -(b[0]-a[0])/l), hs, .2, 20)
# --- now that every house stands, its front
HB = [(h, box(h)) for h in HOUSES+SOLID]; drawn, o = o, []
for p in drawn:
    if isinstance(p, str): o.append(p)
    elif p[5] < 2 or p[6] < .4:
        px, pz, n, u, deg, w, d, h, *_ = p; plain += 1
        put(px+n[0]*d/2, -2.5, pz+n[1]*d/2, w, h+4, d, deg, last, 'texture = "cement"\n')
    else: front(*p)
# --- whatever still opens behind the fronts
G = .5; X0, Z0, NX, NZ = -90, -25, 540, 520
def mark(polys, pad=0):
    """the cells whose middle is in one of the polys, or which come within pad of one"""
    g = [bytearray(NX) for _ in range(NZ)]; h = G/2+pad if pad else 0; slack = .03 if pad else -1e-6
    for p in polys:
        x0,z0,x1,z1 = box(p); axes = [(1, 0), (0, 1)] if pad else []
        for a, b in zip(p, p[1:]+p[:1]):
            l = math.dist(a, b)
            if l: axes.append(((b[1]-a[1])/l, -(b[0]-a[0])/l))
        axes = [(nx, nz, min(x*nx+z*nz for x,z in p)-(abs(nx)+abs(nz))*h+slack, max(x*nx+z*nz for x,z in p)+(abs(nx)+abs(nz))*h-slack) for nx, nz in axes]
        for j in range(max(0,int((z0-pad-Z0)/G)), min(NZ, int((z1+pad-Z0)/G)+1)):
            z = Z0+j*G+G/2; lo, hi = x0-pad-1, x1+pad+1
            for nx, nz, a, b in axes:                      # a convex outline leaves one stretch per row
                a -= z*nz; b -= z*nz
                if abs(nx) < 1e-9:
                    if a > 0 or b < 0: hi = lo-1
                else: a, b = sorted((a/nx, b/nx)); lo = max(lo, a); hi = min(hi, b)
            i0, i1 = max(0, math.ceil((lo-X0)/G-.5)), min(NX-1, math.floor((hi-X0)/G-.5))
            if i1 >= i0: g[j][i0:i1+1] = b'\1'*(i1-i0+1)
    return g
town = [f for f in FREE if f not in OPEN]
near, free, built = mark(town, 2.5), mark(FREE, 1e-3), mark(HOUSES+SOLID)
todo = [[bool(near[j][i] and not free[j][i] and not built[j][i]) for i in range(NX)] for j in range(NZ)]
o.append('# ==== gaps'); fills = 0
for j in range(NZ):
    for i in range(NX):
        if not todo[j][i]: continue
        a = i
        while a < NX and todo[j][a] and a-i < 24: a += 1
        b = j
        while b < NZ and b-j < 24 and all(todo[b][i:a]): b += 1
        for q in range(j, b): todo[q][i:a] = [False]*(a-i)
        x, z = X0+(i+a)/2*G, Z0+(j+b)/2*G; fills += 1
        put(x, -2.5, z, (a-i)*G, 14.5, (b-j)*G, 0, (.36,.32,.26), 'texture = "cement"\n')
o.append('# ==== lamps'); o += lampo
here = os.path.dirname(os.path.abspath(__file__))
open(here+'/../../scenes/vienna-1950/blocks.toml', 'w').write('# The houses along the streets. Written by tools/vienna1950/gen.py;\n# edit the streets there, not here.\n\n[[terrain]] # empty: it only passes the ruins\' pads on\n\n'+'\n'.join(o))
ruins = sum('ruin.toml' in s for s in o)
print(f'{len(HOUSES)} houses: {kit} with fronts, {plain} plain slivers, {ruins} ruins; {ways} storeys one can walk along, {climbs} outside stairs; {fills} gaps filled, {len(LAMPS)} lamps')
if os.environ.get('PLAN'):   # a picture of the plan, 2 pixels a metre
    W, H = NX, NZ; px = bytearray(W*H*4); all_ = mark(HOUSES+SOLID); so = mark(SOLID)
    for j in range(H):
        for i in range(W):
            c = (200,180,90) if so[j][i] else (70,75,90) if all_[j][i] else (225,222,210) if free[j][i] else (30,30,34)
            k = ((H-1-j)*W+(W-1-i))*4; px[k:k+4] = bytes(c+(255,))
    open(os.environ['PLAN'], 'wb').write(px); print(W, H)
