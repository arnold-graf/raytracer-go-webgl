# Writes the people in scenes/people: python3 tools/people/gen.py
# A person stands in the rig's T-pose (docs/npc-animation.md), metres, x right, y up, -z forward;
# heads are drawn around mid-head, limbs from their joint. Each part hangs on one joint.
import math,os
o=[]; skin=[]; M=None; OFF=(0,0,0); EYES=[]
def n(v): return f'{v:.5g}'
def V(v): return '['+', '.join(n(a+b) for a,b in zip(v,OFF))+']'
def mat(c,spec=.12,shin=18,extra='',kind='diffuse'):
    return f'material = "{kind}"\nalbedo = [{", ".join(n(x) for x in c)}]\nspecular = {spec}\nshininess = {shin}\n{extra}'
def put(t,m,small=False): o.append(t+m+('shadow = false\n' if small else ''))   # nobody sees a button's shadow
SMALL=.013
def rot(rx=0,ry=0,rz=0): return ''.join(f'rotate_{a} = {n(v)}\n' for a,v in zip('xyz',(rx,ry,rz)) if abs(v)>1e-6)
def sph(c,r,m,cut=0,rx=0,ry=0,rz=0): put(f'[[sphere]]\ncenter = {V(c)}\nradius = {n(r)}\n'+(f'cut_off = {cut}\n' if cut else '')+rot(rx,ry,rz),m,r<SMALL)
def cyl(c,wb,wt,h,m,rx=0,ry=0,rz=0,extra=''): put(f'[[cylinder]]\npos = {V(c)}\nanchor = [0.5, 0.5, 0.5]\nwidth_bottom = {n(wb)}\nwidth_top = {n(wt)}\nheight = {n(h)}\n'+rot(rx,ry,rz)+extra,m,min(max(wb,wt)/2,h)<SMALL)
def tor(c,R,r,m,rx=0,ry=0,rz=0,arc=None): put(f'[[torus]]\ncenter = {V(c)}\nmajor = {n(R)}\nminor = {n(r)}\n'+(f'arc = [{n(arc[0])}, {n(arc[1])}]\n' if arc else '')+rot(rx,ry,rz),m)
def ring(c,R,h,t,m,rx=0,arc=None): put(f'[[ring]]\ncx = {n(c[0]+OFF[0])}\ncy = {n(c[1]+OFF[1])}\ncz = {n(c[2]+OFF[2])}\nradius = {n(R)}\nheight = {n(h)}\nthickness = {n(t)}\n'+(f'arc = [{arc[0]}, {arc[1]}]\n' if arc else '')+rot(rx),m)
sub=lambda a,b:[x-y for x,y in zip(a,b)]; add=lambda a,b:[x+y for x,y in zip(a,b)]; mul=lambda a,s:[x*s for x in a]
dot=lambda a,b:sum(x*y for x,y in zip(a,b)); L=lambda a:math.sqrt(dot(a,a))
cross=lambda a,b:[a[1]*b[2]-a[2]*b[1],a[2]*b[0]-a[0]*b[2],a[0]*b[1]-a[1]*b[0]]
def egg(a,ra,b,rb,m,ends=3):
    """one rounded cone"""
    if abs(ra-rb)>=L(sub(b,a))*.999: return sph(a if ra>rb else b,max(ra,rb),m)
    put(f'[[rounded_cone]]\nfrom = {V(a)}\nto = {V(b)}\nwidth_from = {n(2*ra)}\nwidth_to = {n(2*rb)}\n',m,max(ra,rb)<SMALL)
def chain(ps,rs,m):
    for i in range(len(ps)-1): egg(ps[i],rs[i],ps[i+1],rs[i+1],m,1 if i<len(ps)-2 else 3)
def arc3(a,b,c,r,m,caps=True):
    """a bent tube through three points"""
    ab,ac=sub(b,a),sub(c,a); nn=cross(ab,ac); k=2*dot(nn,nn)
    ctr=add(a,mul(add(mul(cross(nn,ab),dot(ac,ac)),mul(cross(ac,nn),dot(ab,ab))),1/k))
    N=mul(nn,1/L(nn)); e=sub(a,ctr); R=L(e); X=mul(e,1/R); T=cross(N,X); Z=mul(T,-1)
    g=sub(c,ctr); th=math.degrees(math.atan2(dot(g,T),dot(g,X)))%360
    ry=-math.asin(max(-1,min(1,X[2]))); rx=math.atan2(N[2],Z[2]); rz=math.atan2(X[1],X[0])
    tor(ctr,R,r,m,*map(math.degrees,(rx,ry,rz)),arc=(0,th))
    if caps: sph(a,r,m); sph(c,r,m)
# --- skin that features can sit on
def dist(p,a,ra,b,rb):
    d=sub(b,a); h=max(0,min(1,dot(sub(p,a),d)/max(1e-9,dot(d,d)))); return L(sub(p,add(a,mul(d,h))))-(ra+(rb-ra)*h)
def S(a,ra,b=None,rb=None):
    if b is None: skin.append((a,ra,a,ra)); sph(a,ra,M)
    else: skin.append((a,ra,b,rb)); egg(a,ra,b,rb,M)
def front(x,y,lift=0):
    z=-.3
    for _ in range(90):
        d=min(dist((x,y,z),*s) for s in skin)
        if d<1e-5: break
        z+=d
        if z>.1: z=-.05; break
    return [x,y,z-lift]
DARK=mat((.03,.025,.02),.3,40); WHITE=mat((.82,.8,.75),.5,90)
def head(p):
    global M; skin.clear(); g=p.get; w=g('w',1); fat=g('fat',0); jaw=g('jaw',1); long=g('long',0)
    M=mat(p['skin'],.1,14); blush=mat(g('blush',p['skin']),.1,14); hair=mat(p['hair'],.3,26); brow=mat(g('browc',p['hair']),.12,16)
    S((0,.05,.03),.079,(0,.036,-.014),.071*w)
    S((0,.018,-.02),.066*w,(0,-.074-long,-.050),.027*jaw)
    for s in (-1,1):
        S((s*.045*w,-.03-long*.5,-.006),.024*jaw+.012*fat,(s*.013*jaw,-.074-long,-.046),.021*jaw+.006*fat)
        S((s*.027*w,-.016-.012*fat,-.040-.004*fat),.0405+.008*fat-g('gaunt',0)*.0035)
        S((s*.011,.036,-.0745),.0095*g('ridge',1),(s*.044*w,.031,-.060),.009*g('ridge',1))
    S((-.015*w,-.051-long*.6,-.050),.0345,(.015*w,-.051-long*.6,-.050),.0345)
    if fat: S((-.045,-.098,-.018),.036*fat,(.045,-.098,-.018),.036*fat)
    egg((0,-.055,.018),.050+.016*fat,(0,-.150,.026),.050+.022*fat,M)
    # nose
    hook=g('hook',0); nr=g('nose',.0105); nl=g('nosel',0); by=.02
    b=front(0,by,-.004); tip=[0,-.025-nl,front(0,-.025-nl)[2]-.015-nl*.5]; NM=mat(g('nosec',p['skin']),.16,20)
    if hook: m=[0,.0,(b[2]+tip[2])/2-.007*hook]; egg(b,.0068,m,.0075,M,1); egg(m,.0075,tip,nr,NM)
    else: egg(b,.0065,tip,nr,NM)
    for s in (-1,1): sph((s*nr*.95,tip[1]-.003,tip[2]+nr*.95),nr*.72,NM)
    # eyes: left open here, the eyeballs and upper lids are parts of their own so they can move
    ey=.010; ex=.0315*w; er=.0128*g('eye',1)
    for s in (-1,1):
        c=front(s*ex,ey); c[2]+=er*.56
        up=g('lid',22); lo=g('lolid',30); tilt=s*g('slant',-4); side='l' if s<0 else 'r'
        sph(c,er*1.11,M,.5,180-lo,0,-tilt)
        EYES.append(dict(side=side,at=c,r=er,iris=p['iris'],skin=p['skin'],lid=up,tilt=-tilt))
        if g('bags'): arc3(front(s*(ex-.013),ey-.011,-.002),front(s*ex,ey-.0185,-.001),front(s*(ex+.014),ey-.010,-.002),.0034,M)
        bh=g('browh',.0); bt=g('browt',.0034); ang=g('anger',0)
        i=front(s*.0125*w,.031+bh-ang*.006,.0005); k=front(s*.033*w,.037+bh+ang*.002,.0005); e=front(s*.052*w,.028+bh+ang*.004,0)
        chain([i,k,e],[bt,bt*1.05,bt*.5],brow)
        # ears
        q=(s*.0775*max(w,1),-.002,.014); tor(q,.0165,.0052,M,0,s*-22,90); sph((q[0]-s*.004,q[1],q[2]+.001),.0155,M); sph((q[0]-s*.002,q[1]-.021,q[2]-.006),.0072,M)
    # mouth
    my=-.052-long*.6-g('mouthd',0); mw=g('mouth',.022); sm=g('smile',0); LIP=mat(p['lip'],g('lips',.2),40); t=g('lipt',1)
    for s in (-1,1):
        cr=front(s*mw,my+sm,-.0002)
        egg(front(s*.0035,my+.0036*t,-.0005),.0038*t,cr,.0016,LIP); egg(front(0,my-.0048*t,-.0004),.0048*t,front(s*mw*.82,my-.001+sm*.7,-.0002),.0018,LIP)
        egg(front(0,my,.0026*t),.0011,add(cr,(0,0,-.0012)),.001,DARK,2)
        if g('folds'): arc3(front(s*.0165,-.026,-.0025),front(s*.030*w,-.040,-.002),front(s*.031*w,my-.006,-.003),.0030,M)
    return hair
GOLD=mat((.95,.68,.25),.9,80,'rough = 0.12\n','metal'); STEEL=mat((.75,.75,.78),.9,80,'rough = 0.1\n','metal')
BLUE=mat((.045,.07,.11),.12,14); RED=mat((.50,.05,.045),.15,16); BLACK=mat((.02,.02,.022),.8,70,'reflect = 0.06\n')
TROUSER=mat((.055,.058,.07),.08,12); GLOVE=mat((.74,.72,.66),.1,14)
def guard_head():
    w=1.03; h=head(dict(skin=(.74,.50,.38),hair=(.085,.05,.03),iris=(.16,.10,.05),lip=(.52,.25,.20),w=w,jaw=1.32,nose=.011,hook=.6,lid=10,lolid=20,anger=.9,browt=.0046,ridge=1.3,long=.005,mouth=.021,smile=-.002,folds=1,lipt=.8))
    sph((0,.040,.030),.0845,h,.38,18)
    for s in (-1,1):
        egg((s*.0745,.034,-.018),.0085,(s*.0715,-.022,-.022),.005,h)
        c0=front(s*.004,-.041,.002); c1=front(s*.026,-.046,.004); chain([c0,c1,(s*.044,-.043,-.082),(s*.055,-.030,-.079)],[.0065,.0072,.0038,.0014],h)
    B=mat((.045,.07,.11),.12,14); R=mat((.50,.05,.045),.15,16); P=mat((.02,.02,.022),.9,110,'reflect = 0.12\n')
    cyl((0,.105,.006),.176,.170,.050,B,4); cyl((0,.083,.008),.180,.180,.020,R,4); cyl((0,.139,.008),.170,.196,.026,B,4); tor((0,.152,.009),.097,.0035,R,4)
    cyl((0,.069,-.034),.172,.172,.005,P,-20); tor((0,.081,.007),.0915,.0024,GOLD,4,0,0,(10,170))
    cyl((0,.113,-.083),.030,.030,.006,GOLD,94); sph((0,.113,-.085),.008,P)
    for s in (-1,1): sph((s*.0905,.078,-.008),.0055,GOLD)
# --------------------------------------------------------------- uniform
def slab(x,y0,y1,z,r,m,flat=False):
    """a round-sided body: two upright capsules (cylinders if flat) and the box that joins their fronts"""
    for s in (-1,1):
        if flat: cyl((s*x,(y0+y1)/2,z),2*r,2*r,y1-y0,m)
        else: egg((s*x,y0,z),r,(s*x,y1,z),r,m)
    put(f'[[box]]\npos = {V((0,(y0+y1)/2,z))}\nanchor = [0.5, 0.5, 0.5]\nsize = [{n(2*x)}, {n(y1-y0)}, {n(2*r)}]\n',m)
def chest():   # from the chest joint up
    slab(.080,-.10,.060,.012,.112,BLUE); 
    for y in (.060,-.10): egg((-.080,y,.012),.112,(.080,y,.012),.112,BLUE)
    egg((-.060,.135,.018),.075,(.060,.135,.018),.075,BLUE)
    for s in (-1,1):
        egg((s*.040,.160,.030),.058,(s*.168,.118,.052),.064,BLUE)
        cyl((s*.170,.188,.052),.096,.084,.012,GOLD,0,0,s*-12)
        arc3((s*.016,.192,-.064),(s*.036,.192,-.057),(s*.054,.192,-.042),.0125,RED)
    cyl((0,.186,.012),.158,.148,.070,BLUE); tor((0,.221,.012),.074,.0030,GOLD)
    for y,z in ((.118,-.084),(.060,-.101),(.0,-.101),(-.060,-.101),(-.120,-.099)): sph((0,y,z),.0095,GOLD)
def waist():
    slab(.062,-.02,.20,.014,.106,BLUE)
    for s in (-1,1): tor((s*.062,0,.014),.103,.0155,BLACK,0,0,0,(-90,180) if s>0 else (90,180))
    for z in (-.089,.117): egg((-.062,0,z),.0155,(.062,0,z),.0155,BLACK)
    put(f'[[box]]\npos = {V((0,0,-.103))}\nanchor = [0.5, 0.5, 0.5]\nsize = [0.05, 0.04, 0.010]\n',GOLD); sph((0,0,-.107),.011,GOLD)
    sph((0,.070,-.093),.0095,GOLD)
def hips():
    slab(.062,-.02,.13,-.036,.108,BLUE,True)
    for s in (-1,1): cyl((s*.066,-.11,-.036),.272,.220,.19,BLUE,extra='open_min = true\n')   # the tunic's skirt
    put(f'[[box]]\npos = {V((0,-.1075,-.036))}\nanchor = [0.5, 0.5, 0.5]\nsize = [0.132, 0.185, 0.232]\n',BLUE)
    # the sabre, on his left
    egg((-.195,.03,-.02),.014,(-.245,-.62,.20),.010,BLACK); sph((-.245,-.62,.20),.013,GOLD)
    egg((-.193,.055,-.030),.0125,(-.186,.145,-.060),.0115,BLACK); sph((-.185,.155,-.063),.015,GOLD)
    arc3((-.193,.045,-.03),(-.188,.085,-.088),(-.185,.155,-.066),.0045,GOLD)
def thigh():
    egg((0,-.01,.0),.092,(0,-.40,.0),.060,TROUSER)
    cyl((0,-.110,-.002),.220,.186,.23,BLUE,extra='open_min = true\n')   # skirt that gives way to the leg
def calf():   # boot to the knee
    egg((0,-.05,-.004),.062,(0,-.425,.020),.043,BLACK); cyl((0,-.075,-.003),.126,.136,.05,BLACK)
def foot():
    egg((0,.03,-.006),.047,(0,-.045,-.010),.046,BLACK)
    egg((0,-.060,.012),.041,(0,-.066,-.135),.036,BLACK); cyl((0,-.092,.014),.076,.078,.024,BLACK)
def upperarm(): egg((0,0,0),.062,(.274,0,0),.049,BLUE)
def forearm():
    egg((0,0,0),.049,(.245,0,0),.040,BLUE); cyl((.215,0,0),.096,.090,.065,RED,0,0,90)
    tor((.184,0,0),.046,.0028,GOLD,0,0,90)
def glove():   # thumb forward; side = 1 is the right hand
    egg((.0,0,0),.031,(.070,-.004,0),.036,GLOVE)
    for k in range(4):
        z=-.030+.020*k; l=(.066,.078,.072,.054)[k]
        egg((.078,-.004,z),.0112,(.078+l*.93,-.004-l*.37,z*1.05),.0088,GLOVE)
    egg((.022,-.008,-.022),.013,(.072,-.022,-.058),.0095,GLOVE)
# --------------------------------------------------------------- files
OUT=os.path.join(os.path.dirname(os.path.abspath(__file__)),'../../scenes/people')
def write(name,about,fn):
    global o
    o=[]; fn(); open(f'{OUT}/parts/{name}.toml','w').write(f'# {about}\n# Written by tools/people/gen.py.\n\n'+'\n'.join(o)); return len(o)
J=dict(pelvis=(0,.917,.050),spine=(0,1.050,.0),chest=(0,1.315,0),head=(0,1.644,0),upperarm=(.192,1.441,.065),lowerarm=(.466,1.441,.068),hand=(.739,1.441,.065),thigh=(.089,.932,0),calf=(.089,.532,0),foot=(.089,.104,.036))
def inc(joint,file,at,props=None,**rot):
    s=f'[[include]]\nfile = "parts/{file}.toml"\njoint = "{joint}"\nat = [{", ".join(n(x) for x in at)}]\ntransform_origin = [0, 0, 0]\n'
    s+=''.join(f'rotate_{a} = {n(v)}\n' for a,v in rot.items() if v)
    if props: s+='props = { '+', '.join(f'{k} = {v}' for k,v in props.items())+' }\n'
    return s
def person(name,about,headfn,parts):
    EYES.clear(); total=write(name+'-head',about+': head',headfn); out=[inc('head',name+'-head',J['head'])]
    for e in EYES:
        at=add(J['head'],e['at']); col=lambda c:'['+', '.join(n(x) for x in c)+']'
        out.append(inc('eye_'+e['side'],'eye',at,dict(r=n(e['r']),iris=col(e['iris']))))
        out.append(inc('lid_'+e['side'],'eyelid',at,dict(r=n(e['r']),skin=col(e['skin']),open=n(e['lid']),tilt=n(e['tilt'])))); total+=4
    for joint,file in parts:
        if joint in ('pelvis','spine','chest'): out.append(inc(joint,file,J[joint])); continue
        for side,s in (('l',-1),('r',1)):
            x,y,z=J[joint]; arm=joint in ('upperarm','lowerarm','hand')
            out.append(inc(joint+'_'+side,file,(s*x,y,z),{'side':s} if joint=='hand' else None,y=180 if arm and s<0 else 0))
    open(f'{OUT}/{name}.toml','w').write(f'# {about}: what an [[npc]] with this look wears, standing in the rig\'s T-pose.\n# Each include hangs on one joint of data/rigs/humanoid.yaml; eyes and lids turn in the head.\n# Written by tools/people/gen.py.\n\n'+'\n'.join(out))
os.makedirs(OUT+'/parts',exist_ok=True)
for name,about,fn in (('tunic-chest','Uniform tunic: chest, shoulders, collar',chest),('tunic-waist','Uniform tunic: waist and belt',waist),('tunic-hips','Uniform tunic: hips and sabre',hips),('trouser-thigh','Trouser leg under the skirt of the tunic',thigh),('boot-calf','Boot shaft',calf),('boot-foot','Boot',foot),('sleeve-upper','Uniform sleeve to the elbow',upperarm),('sleeve-lower','Uniform sleeve with its cuff',forearm)): write(name,about,fn)
GLOVE_HEAD='[props]\nside = 1\n\n'
write('glove','White glove, thumb forward (props: side = 1 right, -1 left)',glove)
f=f'{OUT}/parts/glove.toml'; t=open(f).read().replace('\n\n[[','\n\n'+GLOVE_HEAD+'[[',1)
import re
t=re.sub(r'(from|to) = \[([^,]+), ([^,]+), ([^\]]+)\]',lambda m:f'{m[1]} = [{m[2]}, {m[3]}, \'{m[4]} * side\']' if float(m[4]) else m[0],t); open(f,'w').write(t)
person('guard','A guard of the city watch',guard_head,[('chest','tunic-chest'),('spine','tunic-waist'),('pelvis','tunic-hips'),('upperarm','sleeve-upper'),('lowerarm','sleeve-lower'),('hand','glove'),('thigh','trouser-thigh'),('calf','boot-calf'),('foot','boot-foot')])
