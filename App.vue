<script setup lang="ts">
import {ref,computed} from 'vue'
import {Upload,Copy,Moon,Settings,Trash2,RefreshCw,X} from 'lucide-vue-next'
type Pic={id:string,name:string,stamp?:number,size?:number}
const admin=ref(false),allowed=ref(false),back=ref(false),busy=ref(false),prefs=ref(false),pw=ref(''),msg=ref(''),q=ref(''),list=ref<Pic[]>([]),batch=ref<Pic[]>([]),marked=ref<string[]>([]),focus=ref<Pic>(),file=ref<HTMLInputElement>(),replace=ref<HTMLInputElement>(),key=ref(''),format=ref(localStorage.format||'URL'),origin=location.origin
const rows=computed(()=>list.value.filter(x=>x.name.toLowerCase().includes(q.value.toLowerCase())))
function save(f:string){localStorage.format=f}
function theme(){document.body.classList.toggle('dark',localStorage.theme==='深色'||(localStorage.theme!=='浅色'&&matchMedia('(prefers-color-scheme: dark)').matches))}
function toggle(){localStorage.theme=document.body.classList.contains('dark')?'浅色':'深色';theme()}
function auto(){localStorage.theme='';theme()}
theme();matchMedia('(prefers-color-scheme: dark)').onchange=theme
async function api(path:string,body:any=null){
const r=await fetch('/api/'+path,{method:'POST',headers:{'X-YuPic':'1'},body})
if(!r.ok){if(r.status===401){admin.value=allowed.value=false;list.value=[];focus.value=undefined}
throw Error(({401:'密码错误或登录已过期',413:'图片超过 20 MB',415:'格式不支持、文件损坏或超过 2400 万像素',429:'操作频繁，请稍后再试'} as any)[r.status]||'请求失败，请检查文件和服务')}
return r.json()}
async function refresh(){
let s=await api('session');admin.value=s.admin;allowed.value=s.upload
if(back.value&&admin.value)list.value=await api('list')}
async function route(){back.value=location.hash==='#/admin';document.body.classList.toggle('front',!back.value);prefs.value=false;msg.value=pw.value=q.value='';focus.value=undefined;marked.value=[];batch.value=[];list.value=[];try{await refresh()}catch(e){msg.value=e.message}}
window.onhashchange=route;route()
async function login(){try{await api('login?role='+(back.value?'admin':'upload'),pw.value);pw.value=msg.value='';await refresh()}catch(e){msg.value=e.message}}
async function logout(){await api('logout');await route()}
async function ingest(files:File[],id=''){
if(busy.value||!allowed.value||back.value!==!!id||!files.length)return
busy.value=true;let errors=[];batch.value=[]
for(const [i,f] of files.entries()){
try{msg.value='上传中 '+(i+1)+' / '+files.length;if(f.size>20971520)throw Error('超过 20 MB')
let form=new FormData();form.append('image',f);const p=await api(id?'replace?id='+id:'upload',form);if(!id&&!back.value)batch.value.push(p)}
catch(e){errors.push(f.name+' '+e.message)}}
busy.value=false;msg.value=errors.join(' · ')||(id?'已替换，链接保持不变':'上传完成');if(id)await refresh()}
function change(e:any,id=''){ingest([...e.target.files],id);e.target.value=''}
document.onpaste=e=>{if(!back.value&&e.clipboardData?.files.length)ingest([...e.clipboardData.files])}
document.ondragover=e=>e.preventDefault();document.ondrop=e=>{e.preventDefault();if(!back.value&&e.dataTransfer)ingest([...e.dataTransfer.files])}
function url(x:Pic){return origin+'/i/'+x.id}
async function copy(items:Pic[]){let text=items.map(x=>{let u=url(x);return format.value==='Markdown'?'![]('+u+')':format.value==='HTML'?'<img src="'+u+'">':format.value==='BBCode'?'[img]'+u+'[/img]':u}).join('\n');try{await navigator.clipboard.writeText(text);msg.value='已复制 '+items.length+' 条链接'}catch{prompt('请手动复制',text)}}
async function del(ids:string[]){if(!confirm('永久删除 '+ids.length+' 张图片？原外链将失效。'))return;try{for(let id of ids)await api('delete?id='+id);msg.value='已删除'}catch(e){msg.value=e.message}finally{marked.value=[];await refresh()}}
</script>
<template>
<main><header><div class=brand><b><img src="/icons/logo.png" alt="" width="36" height="36"></b>YuPic <small>宇见图床</small></div><div class=row><button title="切换主题" @click="toggle"><Moon/></button><a :href="back?'#/':'#/admin'" style="color:inherit;text-decoration:none">{{back?'返回前台':'管理入口 ↗'}}</a><button v-if="allowed" @click="logout">退出</button></div></header>
<article><input hidden type=file multiple ref="file" accept="image/*" @change="change($event)"><input hidden type=file ref="replace" accept="image/*" @change="change($event,key)">
<div v-if="!back" class=hero><img class=art src="./art.svg"><h1>上传图片</h1><p>点击选择、拖放图片，或粘贴剪贴板中的截图</p><button v-if="allowed" class=primary :disabled="busy" @click="file.click()"><Upload/>选择图片</button></div>
<form v-if="back?!admin:!allowed" class="login panel box" @submit.prevent="login"><img v-if="back" class="login-logo" src="/icons/YuPic-1024.png" alt="YuPic"><h2>{{back?'管理员登录':'验证上传密码'}}</h2><div class="flex gap-2 mt-4"><input type=password required autocomplete="current-password" class="grow p-3 rounded-lg" v-model="pw" placeholder="输入密码"><button class=primary>进入</button></div></form>
<div class=notice role=status>{{msg}}</div>
<template v-if="!back"><div class=note>JPG · PNG · GIF · 静态 WebP　单张 ≤ 20 MB<br>原图公开直链，可能含拍摄位置等元数据，请勿上传隐私图片。</div>
<div v-if="batch.length"><div class=row><select v-model="format"><option v-for="f in ['URL','Markdown','HTML','BBCode']">{{f}}</option></select><button @click="copy(batch)">复制全部</button><button @click="batch=[]">清空结果</button></div><div class="row box result" v-for="x in batch"><img :src="url(x)"><span class=grow>{{x.name}}</span><button @click="copy([x])"><Copy/>复制链接</button></div></div></template>
<template v-else-if="admin"><div class="row mb-5"><h2 class=grow>图片管理 · {{list.length}}</h2><button @click="prefs=!prefs"><Settings/>偏好设置</button></div>
<div v-if="prefs" class="panel box row">链接格式<select v-model="format" @change="save(format)"><option v-for="f in ['URL','Markdown','HTML','BBCode']">{{f}}</option></select><button @click="auto">主题跟随系统</button></div>
<input class=box id=q v-model="q" placeholder="搜索文件名"><div class="row my-4" v-if="marked.length"><button @click="copy(list.filter(x=>marked.includes(x.id)))">复制所选</button><button @click="del(marked)">删除 {{marked.length}} 张</button></div>
<div v-if="!rows.length" class=empty>暂无图片</div>
<div class="grid mt-5"><div class="box card" v-for="x in rows" :key="x.id"><img loading=lazy :src="url(x)+'?v='+x.stamp" @click="focus=x"><div class="row meta"><input type=checkbox v-model="marked" :value="x.id"><b :title="x.name">{{x.name}}</b><button title="复制" @click="copy([x])"><Copy/></button><button title="替换原图" @click="key=x.id;replace.click()"><RefreshCw/></button><button title="删除" @click="del([x.id])"><Trash2/></button></div></div></div>
<div v-if="focus" class=viewer @click.self="focus=null"><div class="panel box"><img :src="url(focus)"><div class=row><span class=grow>{{focus.name}}</span><a :href="url(focus)" :download="focus.name">下载</a><button @click="focus=null"><X/></button></div></div></div></template></article></main></template>
