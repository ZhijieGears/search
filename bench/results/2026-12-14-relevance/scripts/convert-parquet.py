import sys,json,glob,os
import pyarrow.parquet as pq
d=sys.argv[1]
for f in sorted(glob.glob(d+"/*.parquet")):
    t=pq.read_table(f).to_pylist()
    with open(f[:-8]+".jsonl","w") as o:
        for r in t: o.write(json.dumps(r,ensure_ascii=False)+"\n")
    print(os.path.basename(f),len(t),list(t[0]),str(t[0])[:200])
