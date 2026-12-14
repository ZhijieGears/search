import json,os,numpy as np
from safetensors.numpy import load_file
from tokenizers import Tokenizer
D=os.path.expanduser("~/.cache/gears/relevance/miracl/en")
T=Tokenizer.from_file("model/tokenizer.json"); T.no_truncation(); T.no_padding(); E=load_file("model/model.safetensors")["embeddings"].astype(np.float32)
def emb(ts):
    out=np.zeros((len(ts),E.shape[1]),np.float32)
    for a in range(0,len(ts),2000):
        for k,e in enumerate(T.encode_batch(ts[a:a+2000],add_special_tokens=False)):
            ids=[i for i in e.ids if i!=100][:512]
            if ids: out[a+k]=E[ids].mean(0)
    n=np.linalg.norm(out,axis=1,keepdims=True); n[n==0]=1; return out/n
def rows(p): return [(lambda d:d.get("title","")+"\n"+d["text"])(json.loads(l)) for l in open(p)]
V=emb(rows(D+"-corpus.jsonl")[:120000]); Q=emb(rows(D+"-queries.jsonl")[:150])
P=np.array([bin(i).count("1") for i in range(256)],np.uint8)
def bits(X): return np.packbits(X>0,axis=1)
def test(name,V,Q,hide):
    B=bits(V); b=bits(Q); out={}
    for q,bq in zip(Q,b):
        c=V@q; 
        if hide: c=c.copy(); near=np.argpartition(-c,hide)[:hide]; ok=np.ones(len(V),bool); ok[near]=False
        else: ok=np.ones(len(V),bool)
        idx=np.nonzero(ok)[0]; t=set(idx[np.argsort(-c[idx])[:10]]); h=P[B[idx]^bq].sum(1,dtype=np.int32); o=np.argsort(h,kind="stable")
        for n in (200,1000,4000): out.setdefault(n,[]).append(len(t&set(idx[o[:n]]))/10)
    print(name,"dims",V.shape[1],"the nearest",hide,"hidden:",{n:round(float(np.mean(x)),3) for n,x in out.items()},flush=True)
for h in (0,2000): test("potion-base-8M on MIRACL en",V,Q,h)
r=np.random.default_rng(1)
for d in (256,512,1024,2048):
    for lat in (64,200):
        M=r.normal(size=(lat,d)).astype(np.float32); cz=r.normal(size=(300,lat)).astype(np.float32); mu=r.normal(size=d).astype(np.float32)*.5*lat**.5
        mk=lambda n: (lambda X:X/np.linalg.norm(X,axis=1,keepdims=True))((cz[r.integers(0,300,n)]+r.normal(size=(n,lat)).astype(np.float32))@M+mu+r.normal(size=(n,d)).astype(np.float32)*lat**.5*.2)
        V2=mk(60000); Q2=mk(60)
        for h in (0,2000): test(f"made, {lat} latent",V2,Q2,h)
