# pairs find; in the first 400 the characters add, and the words of the query without their particle, counted as beginnings of words
import json,math,os,collections,re
D=os.path.expanduser("~/.cache/gears/relevance/miracl/ko-")
J=sorted("은 는 이 가 을 를 의 에 에서 에게 에게서 께 께서 으로 로 으로서 로서 으로써 로써 와 과 도 만 까지 부터 마다 이나 나 이란 란 이라는 라는 이라고 라고 인 이며 이고 보다 처럼 한테 하고 은? 에는 에서는 에서의 으로는 로는 이었던 이다 입니다 인가 인가요 일까 이야 야".split(),key=len,reverse=True)
def stem(w):
    for j in J:
        if w.endswith(j) and len(w)-len(j)>=2: return w[:-len(j)]
    return w
rel=collections.defaultdict(set)
for l in open(D+"qrels.jsonl"):
    d=json.loads(l)
    if d["score"]>0: rel[d["query-id"]].add(d["corpus-id"])
W=lambda t: re.findall(r"[가-힣]+|[a-z0-9]+",t.lower())
def pairs(ws):
    o=[]
    for w in ws: o+= ([w[i:i+2] for i in range(len(w)-1)] or [w]) if "가"<=w[0]<="힣" else [w]
    return o
Q=[(d["id"],W(d["text"])) for d in map(json.loads,open(D+"queries.jsonl"))]
need=set(t for _,q in Q for t in pairs(q)); idx=collections.defaultdict(list); ids=[];L=[];docs=[]
for i,l in enumerate(open(D+"corpus.jsonl")):
    d=json.loads(l); w=W(d.get("title","")+"\n"+d["text"]); p=pairs(w); ids.append(d["id"]); L.append(len(p)); docs.append(w)
    for t,n in collections.Counter(p).items():
        if t in need: idx[t].append((i,n))
N=len(ids); avg=sum(L)/N; res=collections.defaultdict(list); rc=collections.defaultdict(list)
for qid,q in Q:
    R=rel[qid]
    if not R: continue
    s=collections.defaultdict(float)
    for t in set(pairs(q)):
        P=idx[t]; idf=math.log(1+(N-len(P)+.5)/(len(P)+.5))
        for d,tf in P: s[d]+=idf*tf*2.2/(tf+1.2*(.25+.75*L[d]/avg))
    top=sorted(s,key=lambda d:(-s[d],d))[:400]
    ch={c:{d:sum(w.count(c) for w in docs[d]) for d in top} for c in set("".join(w for w in q if "가"<=w[0]<="힣"))}
    st={x:{d:sum(w.startswith(x) for w in docs[d]) for d in top} for x in set(stem(w) for w in q if "가"<=w[0]<="힣")}
    ex={x:{d:sum(w==x or stem(w)==x for w in docs[d]) for d in top} for x in st}
    def add(s,F):
        for tf in F.values():
            n=sum(1 for v in tf.values() if v); idf=math.log(1+(len(top)-n+.5)/(n+.5))
            for d,v in tf.items():
                if v: s[d]=s[d]+idf*v*2.2/(v+1.2*(.25+.75*L[d]/avg))
    for name,Fs in (("pairs",[]),("characters",[ch]),("beginnings",[st]),("stems",[ex]),("characters+beginnings",[ch,st]),("characters+stems",[ch,ex])):
        s2={d:s[d] for d in top}
        for F in Fs: add(s2,F)
        o=sorted(top,key=lambda d:(-s2[d],d))
        res[name].append(sum(1/math.log2(i+2) for i,d in enumerate(o[:10]) if ids[d] in R)/sum(1/math.log2(i+2) for i in range(min(10,len(R))))); rc[name].append(sum(ids[d] in R for d in o[:100])/len(R))
b=res["characters"]
for k,v in res.items():
    d=[y-x for x,y in zip(b,v)]; m=sum(d)/len(d); print("%-24s nDCG@10 %.4f R@100 %.4f minus characters %+.4f se %.4f"%(k,sum(v)/len(v),sum(rc[k])/len(rc[k]),m,sum((x-m)**2 for x in d)**.5/len(d)))
