import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { ref } from 'vue'
function setup(request) {
 const source = readFileSync(new URL('../src/LogSearchPanel.vue', import.meta.url), 'utf8').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
 return runInNewContext(`${source}\n;({search,cancel,from,to,mode,levels,busy,result,error})`, {ref,watch(){},defineProps:()=>({services:[{id:'svc'}],request,preferredApp:''}),onBeforeUnmount(){},AbortController,URLSearchParams,Date,Intl})
}
test('search sends absolute timestamps and selected levels', async()=>{
 let url
 const s=setup(async path=>{url=new URL(path,'http://localhost');return {entries:[]}})
 s.from.value='2026-11-20T14:00:00';s.to.value='2026-11-20T15:00:00';s.levels.value=['ERROR']
 await s.search();assert.equal(url.searchParams.get('levels'),'ERROR');assert.match(url.searchParams.get('from'),/Z$/);assert.equal(s.busy.value,false)
})
test('cancelled response cannot overwrite subsequent results', async()=>{
 let finish
 const s=setup(()=>new Promise(resolve=>{finish=resolve}))
 const pending=s.search();s.cancel();finish({entries:['stale']});await pending
 assert.equal(s.result.value,null);assert.equal(s.busy.value,false)
})
test('invalid interval and empty level selection never start scans',async()=>{
 let calls=0;const s=setup(async()=>{calls++})
 s.from.value='2026-11-20T15:00:00';s.to.value='2026-11-20T14:00:00';await s.search();assert.equal(calls,0);assert.ok(s.error.value)
 s.levels.value=[];await s.search();assert.equal(calls,0);assert.match(s.error.value,/级别/)
})
