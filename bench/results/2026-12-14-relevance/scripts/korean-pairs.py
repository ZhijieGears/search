import json,os,re
D=os.path.expanduser("~/.cache/gears/relevance/miracl/ko-")
def pairs(t):
    o=[]
    for w in re.findall(r"[가-힣]+|[a-z0-9]+",t.lower()):
        if re.match(r"[가-힣]",w): o+= [w[i:i+2] for i in range(len(w)-1)] or [w]
        else: o.append(w)
    return o
for k in ("corpus","queries"):
    m={}
    for l in open("ko-%s.tok.jsonl"%k): d=json.loads(l); m[d["id"]]=d["text"]
    a=open("ko-%s.pairs.jsonl"%k,"w"); b=open("ko-%s.both.jsonl"%k,"w")
    for l in open(D+k+".jsonl"):
        d=json.loads(l); p=" ".join(pairs(d.get("title","")+"\n"+d["text"]))
        a.write(json.dumps({"id":d["id"],"text":p},ensure_ascii=False)+"\n"); b.write(json.dumps({"id":d["id"],"text":p+" "+" ".join("m:"+x for x in m[d["id"]].split())},ensure_ascii=False)+"\n")
