// Langue : ?lang=fr|en (mémorisé), sinon le choix déjà mémorisé, sinon la première langue du navigateur
// parmi fr et en, anglais par défaut. Stockée dans localStorage : pas de cookie.
(()=>{
  const ok=x=>x==='fr'||x==='en';
  let l=null;
  try{const q=new URLSearchParams(location.search).get('lang');if(ok(q)){localStorage.setItem('lang',q);const u=new URL(location.href);u.searchParams.delete('lang');history.replaceState(null,'',u.pathname+u.search+u.hash)}l=localStorage.getItem('lang')}catch(e){}
  if(!ok(l))l=(navigator.languages||[navigator.language||'']).map(x=>String(x).slice(0,2).toLowerCase()).find(ok)||'en';
  window.LANG=l;window.LOC=l==='en'?'en-GB':'fr-FR';
  window.L=(fr,en)=>l==='en'?en:fr;
  document.documentElement.lang=l;
  // Messages renvoyés par l'API (en français côté serveur)
  const M={
    "doucement : un incident à la fois par visiteur":"easy: one incident at a time per visitor",
    "quelqu'un vient déjà de casser un pod, regardez-le revenir":"someone just broke a pod, watch it come back",
    "l'éviction a échoué (voir les logs)":"the eviction failed (see the logs)",
    "vous venez d'évincer le pod qui vous a servi cette page, Kubernetes le recrée":"you just evicted the pod that served you this page, Kubernetes is recreating it",
    "mode démo : commande live disponible seulement sur le vrai cluster":"demo mode: live commands only work on the real cluster",
    "une montée en charge par visiteur toutes les 4 minutes":"one load test per visitor every 4 minutes",
    "une montée en charge est déjà en cours ou vient de se terminer : regardez l'autoscaler":"a load test is already running or just finished: watch the autoscaler",
    "90 s de trafic envoyées au site depuis l'intérieur du cluster":"90 s of traffic sent to the site from inside the cluster",
    "le cluster est déjà en train de se réparer, réessayez dans quelques secondes":"the cluster is already healing itself, try again in a few seconds"
  };
  window.tmsg=m=>l==='en'&&M[m]||m;
  // Textes statiques : data-en remplace le contenu, data-en-<attribut> remplace l'attribut
  if(l==='en')for(const e of document.querySelectorAll('*')){
    if(e.hasAttribute('data-en'))e.innerHTML=e.getAttribute('data-en');
    for(const a of [...e.attributes])if(a.name.startsWith('data-en-'))e.setAttribute(a.name.slice(8),a.value);
  }
  for(const a of document.querySelectorAll('.lang a'))if(a.lang===l)a.setAttribute('aria-current','true');
})();
// Jeton visiteur : 8 caractères aléatoires, propres à cet onglet, envoyés au site pour que le flux de logs
// puisse surligner VOS requêtes. Ni cookie, ni IP, ni empreinte : il disparaît en fermant l'onglet.
(()=>{
  let v;try{v=sessionStorage.getItem('pv');if(!v){v=[...crypto.getRandomValues(new Uint8Array(4))].map(b=>b.toString(16).padStart(2,'0')).join('');sessionStorage.setItem('pv',v)}}catch(e){v=''}
  window.portfolioVisitor=v;
  const f=window.fetch.bind(window);
  window.fetch=(u,o={})=>{
    const s=typeof u==='string'?u:u.url||'';
    if(v&&(s.startsWith('/')&&!s.startsWith('//'))){const h=new Headers(o.headers||{});h.set('X-Visitor',v);o={...o,headers:h}}
    return f(u,o);
  };
})();
// Simulation du cluster, utilisée seulement si l'API ne répond pas (aperçu hors cluster).
// Le terminal intégré réutilise l'instance de la page parente : un pod cassé d'un côté se voit de l'autre.
window.portfolioSim=(()=>{try{if(window.parent!==window&&window.parent.portfolioSim)return window.parent.portfolioSim}catch(e){}
return (()=>{
  const nodes=['k3s-1','k3s-2','k3s-3'],id=()=>Math.random().toString(36).slice(2,7);
  let pods=nodes.map((n,i)=>({name:'portfolio-7c9f6d-'+id(),node:n,phase:'Running',ready:true,restarts:0,started:new Date(Date.now()-(30+i)*36e5).toISOString(),t:Date.now()}));
  return{
    status(){
      const now=Date.now(),t=now/1000;
      pods=pods.filter(p=>!(p.phase==='Terminating'&&now-p.t>4000));
      pods.forEach(p=>{if(p.phase==='Pending'&&now-p.t>2000)p.phase='Running';if(p.phase==='Running'&&!p.ready&&now-p.t>6000)p.ready=true});
      return{mode:'demo',generated_at:new Date().toISOString(),served_by:{pod:pods.find(p=>p.ready)?.name||'?',node:'k3s-1'},
        nodes:nodes.map((n,i)=>({name:n,ready:true,roles:'control-plane,etcd',cpu:.12+.05*i+.03*Math.sin(t/9+i),mem:.41+.04*i,pods:pods.filter(p=>p.node===n).length})),
        pods:pods.map(p=>({...p})),
        traffic:{rps:2.4+Math.sin(t/40),p95_ms:11+3*Math.sin(t/17),error_rate:0,spark:Array.from({length:30},(_,i)=>2.2+Math.sin((t-(30-i)*60)/400)*1.3+Math.random()*.4)},
        slo:{target:.999,availability:.99962,budget_left:.62,window:'30j'},deploy:{sha:'a1f3c2e',built_at:new Date(Date.now()-2*864e5).toISOString()}};
    },
    chaos(target){
      if(pods.some(p=>p.phase!=='Running'||!p.ready))return{status:409,body:{message:'le cluster est déjà en train de se réparer, réessayez dans quelques secondes'}};
      const v=pods.find(p=>p.ready&&p.name===target)||pods.find(p=>p.ready);v.phase='Terminating';v.ready=false;v.t=Date.now();
      const n=[...nodes].sort((a,b)=>pods.filter(p=>p.node===a&&p.phase!=='Terminating').length-pods.filter(p=>p.node===b&&p.phase!=='Terminating').length)[0];
      pods.push({name:'portfolio-7c9f6d-'+id(),node:n,phase:'Pending',ready:false,restarts:0,started:new Date().toISOString(),t:Date.now()});
      return{status:202,body:{ok:true,victim:v.name}};
    }
  };
})();
})();
