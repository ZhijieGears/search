import json,sys
out,lang=sys.argv[1],sys.argv[2]
corp=[];seen={};qs=[];rels=[]
for f in sys.argv[3:]:
    for a in json.load(open(f))["data"]:
        for p in a["paragraphs"]:
            c=p["context"]
            if c not in seen:
                seen[c]="p%d"%len(seen); corp.append({"id":seen[c],"title":"" if lang=="zh" else a.get("title",""),"text":c})
            for q in p["qas"]:
                if q.get("is_impossible"): continue
                i="q%d"%len(qs); qs.append({"id":i,"text":q["question"]}); rels.append({"query-id":i,"corpus-id":seen[c],"score":1})
step=max(1,len(qs)//2000); keep=set(q["id"] for q in qs[::step])
for n,r in (("corpus",corp),("queries",[q for q in qs if q["id"] in keep]),("qrels",[r for r in rels if r["query-id"] in keep])):
    with open(f"{out}-{n}.jsonl","w") as o:
        for x in r: o.write(json.dumps(x,ensure_ascii=False)+"\n")
    print(out,n,len(r))
