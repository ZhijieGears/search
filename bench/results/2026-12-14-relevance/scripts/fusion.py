import json,math,os,re,sys,numpy as np, collections
from scipy import sparse
from safetensors.numpy import load_file
from tokenizers import Tokenizer
import snowballstemmer
D=os.path.expanduser("~/.cache/gears/relevance/miracl/"); L=sys.argv[1]; st=snowballstemmer.stemmer({"en":"english","de":"german"}[L])
C=[json.loads(l) for l in open(D+L+"-corpus.jsonl")]; Q=[json.loads(l) for l in open(D+L+"-queries.jsonl")]
rel=collections.defaultdict(set)
for l in open(D+L+"-qrels.jsonl"):
    d=json.loads(l)
    if d["score"]>0: rel[d["query-id"]].add(d["corpus-id"])
Q=[q for q in Q if rel[q["id"]]]
memo={}
def toks(t):
    o=[]
    for w in re.findall(r"\w+",t.lower()):
        if w not in memo: memo[w]=st.stemWord(w)
        o.append(memo[w])
    return o
voc={}; rows=[];cols=[];vals=[];lens=[]
for i,d in enumerate(C):
    c=collections.Counter(toks(d["title"]+"\n"+d["text"])); lens.append(sum(c.values()))
    for w,n in c.items(): rows.append(i); cols.append(voc.setdefault(w,len(voc))); vals.append(n)
lens=np.array(lens,float); tf=np.array(vals,float); r=np.array(rows); N=len(C)
X=sparse.csr_matrix((tf*2.2/(tf+1.2*(.25+.75*lens[r]/lens.mean())),(r,cols)),shape=(N,len(voc))).tocsc(); del rows,vals
df=np.diff(X.indptr); idf=np.log(1+(N-df+.5)/(df+.5))
T=Tokenizer.from_file("model/tokenizer.json"); T.no_truncation(); T.no_padding(); E=load_file("model/model.safetensors")["embeddings"].astype(np.float32)
def emb(ts):
    out=np.zeros((len(ts),E.shape[1]),np.float32)
    for a in range(0,len(ts),2000):
        for k,e in enumerate(T.encode_batch(ts[a:a+2000],add_special_tokens=False)):
            ids=[i for i in e.ids if i!=100][:512]
            if ids: out[a+k]=E[ids].mean(0)
    n=np.linalg.norm(out,axis=1,keepdims=True); n[n==0]=1; return out/n
V=emb([d["title"]+"\n"+d["text"] for d in C]); QV=emb([q["text"] for q in Q]); K=100
runs=[]
for q,v in zip(Q,QV):
    s=np.zeros(N)
    for w in set(toks(q["text"])):
        if w in voc: j=voc[w]; a,b=X.indptr[j],X.indptr[j+1]; s[X.indices[a:b]]+=idf[j]*X.data[a:b]
    c=V@v; t=np.argsort(-s,kind="stable")[:K]; t=t[s[t]>0]; n=np.argsort(-c,kind="stable")[:K]
    runs.append((t,n,s,c,[C[i]["id"] for i in range(0)],rel[q["id"]]))
    u=set(t)|set(n); runs[-1]=(list(t),list(n),{i:s[i] for i in u},{i:float(c[i]) for i in u},{i:C[i]["id"] for i in u},rel[q["id"]])
def score(m,a,run):
    t,n,s,c,ids,R=run; u=set(t)|set(n); f={}
    rt={d:i+1 for i,d in enumerate(t)}; rn={d:i+1 for i,d in enumerate(n)}
    if m.startswith("rrf"):
        if "fill" in m: rt={d:i+1 for i,d in enumerate(sorted(u,key=lambda d:-s[d]))}; rn={d:i+1 for i,d in enumerate(sorted(u,key=lambda d:-c[d]))}
        for d in u: f[d]=(a/(60+rt[d]) if d in rt else 0)+((1-a)/(60+rn[d]) if d in rn else 0)
    else:
        ms=max((s[d] for d in t),default=1); mc=max(c[d] for d in n); lo_s=min((s[d] for d in t),default=0); lo_c=min(c[d] for d in n)
        if "theory" in m: lo_s,lo_c=0,-1
        g=lambda x,lo,hi: 1 if hi==lo else (x-lo)/(hi-lo)
        for d in u:
            x=g(s[d],lo_s,ms) if d in rt or "fill" in m else 0; y=g(c[d],lo_c,mc) if d in rn or "fill" in m else 0
            f[d]=a*x+(1-a)*y
    top=sorted(u,key=lambda d:(-f[d],d))[:100]
    return sum(1/math.log2(i+2) for i,d in enumerate(top[:10]) if ids[d] in R)/sum(1/math.log2(i+2) for i in range(min(10,len(R)))), sum(ids[d] in R for d in top)/len(R)
def show(name,x): x=np.array(x); print(f"{name:34s} nDCG@10 {x[:,0].mean():.4f} (se {x[:,0].std()/len(x)**.5:.4f}) R@100 {x[:,1].mean():.4f}"); return x[:,0]
print(L,N,len(Q)); show("text only",[score("rrf",1,r) for r in runs]); show("vectors only",[score("rrf",0,r) for r in runs])
base=None; grid=[i/20 for i in range(1,20)]
for m in ("rrf","rrf fill","minmax","minmax fill","theory","theory fill"):
    eq=show(m+", equal weights",[score(m,.5,r) for r in runs])
    S={a:np.array([score(m,a,r) for r in runs]) for a in grid}; half=np.arange(len(runs))%2; best=np.zeros((len(runs),2)); A=[]
    for h in (0,1): a=max(grid,key=lambda a:S[a][half!=h,0].mean()); best[half==h]=S[a][half==h]; A.append(a)
    x=show(m+f", tuned on the other half {A}",best)
    if base is None: base=(eq,x)
    else: 
        for y,b,l in ((eq,base[0],"equal"),(x,base[1],"tuned")): d=y-b; print(f"    minus rrf ({l}) {d.mean():+.4f} se {d.std()/len(d)**.5:.4f}")
