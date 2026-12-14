import { Garu } from 'garu-ko'; import fs from 'fs';
const g = await Garu.load(); const D=process.env.HOME+'/.cache/gears/relevance/miracl/ko-'; let bad=0;
for (const k of ['queries','corpus']) { const o=[]; let n=0;
 for (const l of fs.readFileSync(D+k+'.jsonl','utf8').split('\n')) { if(!l) continue; const d=JSON.parse(l); const t=((d.title?d.title+'\n':'')+d.text); let m=[]; for (const s of t.split(/\n|(?<=[.?!])\s/)) { if(!s.trim()) continue; try { for (const x of g.analyze(s).tokens) if(!/^[JESX]/.test(x.pos)||/^S[LNH]$/.test(x.pos)) m.push(x.text.toLowerCase().replace(/\s+/g,'')) } catch(e) { bad++ } }
  o.push(JSON.stringify({id:d.id,title:'',text:m.join(' ')})); if(++n%10000==0) console.log(k,n,bad) } fs.writeFileSync(`ko-${k}.tok.jsonl`,o.join('\n')+'\n') }
console.log('bad',bad)
