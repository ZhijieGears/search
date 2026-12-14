# BM25 of pairs (and morphemes), characters added in the first 400 with the statistics of those
import json,math,os,collections,sys
D=os.path.expanduser("~/.cache/gears/relevance/miracl/ko-")
rel=collections.defaultdict(set)
for l in open(D+"qrels.jsonl"):
    d=json.loads(l)
    if d["score"]>0: rel[d["query-id"]].add(d["corpus-id"])
def toks(f): return [(d["id"],d["text"].split()) for d in map(json.loads,open(f))]
Q=toks("ko-queries.both.jsonl")
need=set(t for _,q in Q for t in q)
ids=[];idx=collections.defaultdict(list);lens={"pairs":[],"both":[]};chars=[]
for i,(k,ts) in enumerate(toks("ko-corpus.both.jsonl")):
    ids.append(k); p=[t for t in ts if not t.startswith("m:")]; lens["pairs"].append(len(p)); lens["both"].append(len(ts))
    for t,n in collections.Counter(ts).items():
        if t in need: idx[t].append((i,n))
    chars.append(collections.Counter("".join(t[0] for t in p)))
N=len(ids); res={}
for mode in ("pairs","both"):
    L=lens[mode]; avg=sum(L)/N
    for rr in (False,True):
        nd=[];rc=[]
        for qid,q in Q:
            if not rel[qid]: continue
            s=collections.defaultdict(float)
            for t in set(q):
                if mode=="pairs" and t.startswith("m:"): continue
                P=idx[t]; idf=math.log(1+(N-len(P)+.5)/(len(P)+.5))
                for d,tf in P: s[d]+=idf*tf*2.2/(tf+1.2*(.25+.75*L[d]/avg))
            top=sorted(s,key=lambda d:(-s[d],d))[:400]
            if rr:
                cs=set(c for t in q if not t.startswith("m:") for c in t); w={c:sum(1 for d in top if chars[d][c]) for c in cs}
                for d in top:
                    for c in cs:
                        tf=chars[d][c]
                        if tf: s[d]+=math.log(1+(len(top)-w[c]+.5)/(w[c]+.5))*tf*2.2/(tf+1.2*(.25+.75*L[d]/avg))
                top.sort(key=lambda d:(-s[d],d))
            R=rel[qid]; nd.append(sum(1/math.log2(i+2) for i,d in enumerate(top[:10]) if ids[d] in R)/sum(1/math.log2(i+2) for i in range(min(10,len(R))))); rc.append(sum(ids[d] in R for d in top[:100])/len(R))
        res[mode,rr]=nd; print(mode,"characters" if rr else "",round(sum(nd)/len(nd),4),round(sum(rc)/len(rc),4))
a,b=res["pairs",True],res["both",True]; d=[y-x for x,y in zip(a,b)]; m=sum(d)/len(d); print("paired",m,"se",(sum((x-m)**2 for x in d))**.5/len(d))
