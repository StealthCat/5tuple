// Offline design study. Only local, invented observations are used.
const $ = selector => document.querySelector(selector);
const icons = {
  overview: '<rect x="3" y="3" width="7" height="7" rx="1.4"/><rect x="14" y="3" width="7" height="7" rx="1.4"/><rect x="3" y="14" width="7" height="7" rx="1.4"/><rect x="14" y="14" width="7" height="7" rx="1.4"/>',
  investigate: '<circle cx="10" cy="10" r="7"/><path d="m15 15 6 6M6 10h2l2-3 2 6 2-3"/>',
  devices: '<rect x="2" y="4" width="16" height="12" rx="2"/><path d="M6 20h6m-3-4v4"/><rect x="15" y="9" width="7" height="12" rx="1.5" fill="var(--icon-bg)"/>',
  pulse: '<path d="M2 12h5l3-9 4 18 3-9h5"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.4 1.4m11.2 11.2L19 19M5 19l1.4-1.4M17.6 6.4 19 5"/>',
  moon: '<path d="M21 13A9 9 0 0 1 11 3a9 9 0 1 0 10 10Z"/>',
  sliders: '<path d="M3 7h3m4 0h11M3 17h11m4 0h3"/><circle cx="8" cy="7" r="2.2"/><circle cx="16" cy="17" r="2.2"/>',
  right: '<path d="m9 5 7 7-7 7"/>', down: '<path d="m6 9 6 6 6-6"/>',
  arrow: '<path d="M3 12h17m-6-6 6 6-6 6"/>', close: '<path d="m6 6 12 12M6 18 18 6"/>',
  check: '<circle cx="12" cy="12" r="9"/><path d="m8 12 3 3 5-6"/>',
  alert: '<path d="M12 3 1 21h22L12 3Zm0 6v5m0 3v.3"/>',
  laptop: '<rect x="4" y="5" width="16" height="12" rx="1.5"/><path d="M2 19h20"/>',
  phone: '<rect x="6" y="2" width="12" height="20" rx="2"/><path d="M11 18h2"/>',
  server: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.1M7 16.5h.1"/>',
  tv: '<rect x="2" y="4" width="20" height="14" rx="2"/><path d="M9 21h6"/>',
  flask: '<path d="M9 3h6m-5 0v7L4 19q-1 2 2 2h12q3 0 2-2l-6-9V3m-6 11h8"/>',
  filter: '<path d="M3 6h18M6 12h12M9 18h6"/>',
  trend: '<path d="m3 17 7-7 4 4 7-9m-7 0h7v7"/>'
};
function icon(name) {
  return `<svg class="icon" aria-hidden="true" viewBox="0 0 24 24">${icons[name]}</svg>`;
}
const num = n => n.toLocaleString('en-US');
const sum = a => a.reduce((n,x) => n+x, 0);
const devices = [
  ['Studio Mac', '192.0.2.14', 'laptop', 33],
  ['Media server', '192.0.2.32', 'server', 26],
  ['Living room TV', '192.0.2.61', 'tv', 18],
  ['Office phone', '2001:db8::8', 'phone', 13],
  ['Guest laptop', '192.0.2.98', 'laptop', 10]
];
const peers = ['198.51.100.42','203.0.113.19','198.51.100.72','203.0.113.65'];
const rates = [272,258,296,305,313,282,310,355,469,412,397,432,335,320,340,299,322,280,292,348,411,427,564,471,515,404,372,327,326,303,366,384,419,387,371,401,438,572,544,781,687,899,1284,1018,870,919,710,621,644,546,515,429,408,458,372,345,401,376,395,368];
const prior = rates.map((v,i) => Math.round(310+60*Math.sin(i*.36)+45*Math.cos(i*.9)+v*.09));
const time = i => i===60 ? '14:00' : '13:'+String(i).padStart(2,'0');
const params = new URLSearchParams(location.search);
const choice = (key, values) => values.includes(params.get(key)) ? params.get(key) : values[0];
const state = {
  view:choice('view',['overview','investigate','devices','device']),
  study:choice('study',['current','ledger']),
  theme:choice('theme',['light','dark']),
  mode:choice('mode',['detail','aggregate']),
  health:choice('health',['healthy','degraded','empty']),
  range:choice('range',['hour','peak']), id:0, filter:null, protocol:'All'
};
const panel = $('dialog');
const action = (key,text,cls='') => `<button type="button" class="${cls}" data-action="${key}">${text}</button>`;
const tool = (key,label,symbol) => `<button type="button" data-action="${key}" aria-label="${label}" title="${label}">${icon(symbol)}</button>`;
function navigation() {
  const nav = [['overview','Overview'],['investigate','Investigate'],['devices','Devices']];
  return `<div class="bar">
    <button class="brand" data-action="overview"><img src="mark.svg" width="36" height="36" alt="">FlowWatch</button>
    <nav aria-label="Main">${nav.map(([key,label])=>`<button data-action="${key}" ${(state.view==='device'?'devices':state.view)===key?'aria-current="page"':''}>${icon(key)}${label}</button>`).join('')}</nav>
    <div class="tools">${action('settings',icon('flask')+'Synthetic demo','demo')}
    ${tool('theme','Switch to '+(state.theme==='light'?'dark':'light')+' theme',state.theme==='light'?'moon':'sun')}
    ${tool('settings','Design settings','sliders')}</div></div>`;
}
// Each minute is partitioned among five sources. The first contributes
// disproportionately during the spike, so the drill-down tells a different story.
function sourceCount(rate, minute, id) {
  const pct = minute>=40 && minute<45 ? [63,14,10,8,5][id] : devices[id][3];
  if (id===0) return rate*60-sum([1,2,3,4].map(i=>sourceCount(rate,minute,i)));
  return Math.round(rate*60*pct/100);
}
function windowData() {
  const peak = state.range==='peak';
  const start = peak ? 40 : 0, end = peak ? 45 : 60;
  const device = state.view==='device';
  const known = i => state.health!=='degraded' || i<29 || i>32;
  const samples = rates.map((r,i)=>known(i)?r:null).slice(start,end);
  const counts = devices.map((_,id)=>samples.map((r,i)=>r===null?null:sourceCount(r,i+start,id)));
  const values = device ? counts[state.id].map(n=>n===null?null:n/60) : samples;
  const baseline = peak ? rates.slice(35,40) : prior;
  const previous = device ? baseline.map(v=>sourceCount(v,-1,state.id)/60) : baseline;
  return {start,end,values,previous,counts:counts.map(sum),
    records:Math.round(sum(values)*60), peak, gap:values.includes(null)};
}
function heading(title, prefix='') {
  const {start,end,peak} = windowData();
  return `<div class="heading"><div>${prefix}<h1>${title}</h1></div>
    <div class="range"><span>Dec 1, 2026<span class="dateSep"> · </span>${time(start)}–${time(end)} UTC</span>
    ${action('range',icon('clock')+(peak?'Peak · 5 min':'Last hour')+icon('down'),'outline')}</div></div>`;
}
function plot(data) {
  const {values,previous,start,end,peak,gap} = data;
  const compact = matchMedia('(max-width: 600px)').matches;
  const w = compact ? 320 : 740, h = compact ? 165 : 188;
  const maximum = Math.max(...values,...previous);
  const ceiling = Math.ceil(maximum/200)*200;
  const x = i => w*(i+.5)/values.length;
  const y = v => h*(1-v/ceiling);
  const point = (i,v) => x(i).toFixed(1)+','+y(v).toFixed(1);
  function path(a,area) {
    let d = '';
    a.forEach((v,i)=>{
      if (v===null) return;
      if (a[i-1]==null) d+=area ? 'M'+point(i,0)+'L' : 'M';
      else d+='L';
      d+=point(i,v);
      if(area && a[i+1]==null) d+='L'+point(i,0)+'Z';
    });
    return d;
  }
  const pos = values.indexOf(Math.max(...values));
  const peakLabel = time(start+pos)+' · '+num(Math.round(values[pos]))+'/s';
  const ticks = peak ? [0,1,2,3,4,5] : compact ? [0,15,30,45,60] : [0,10,20,30,40,50,60];
  const bars = state.study==='ledger';
  return `<div class="plot" role="img" aria-label="Decoded records per second in one-minute windows. Peak ${peakLabel}. ${gap?'No data from 13:29 to 13:33.':''}">
    ${[0,1,2,3,4].map(i=>`<span class="tick" style="bottom:${25*i}%"><b>${num(ceiling*i/4)}</b></span>`).join('')}
    <svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="none" aria-hidden="true">
      <defs><linearGradient id="wash" x2="0" y2="1"><stop stop-color="var(--series)" stop-opacity=".29"/><stop offset="1" stop-color="var(--series)" stop-opacity=".025"/></linearGradient></defs>
      ${bars?values.map((v,i)=>v==null?'':`<rect x="${x(i)-w/values.length*.38}" y="${y(v)}" width="${w/values.length*.76}" height="${h-y(v)}" fill="var(--series)"/>`).join(''):`<path d="${path(values,true)}" fill="url(#wash)"/><path d="${path(values,false)}" class="trace"/>`}
      <path d="${path(previous,false)}" class="trace prior"/>
      <path d="M${point(pos,0)}L${point(pos,values[pos])}" class="guide"/>
    </svg>
    ${gap?'<div class="gap" title="Four minutes without data"></div>':''}
    <div class="pin" style="left:${100*x(pos)/w}%;top:${100*y(values[pos])/h}%"><span>${peakLabel}</span></div>
    <div class="axis">${ticks.map(i=>`<span>${time(start+i)}</span>`).join('')}</div>
  </div>`;
}
function chart() {
  const data = windowData();
  const {records,previous,peak,gap} = data;
  const pct = (records/(60*sum(previous))-1)*100;
  const device = state.view==='device';
  const change = gap ? '<small>Partial coverage</small>' : `<span class="delta">${pct<0?'↓':icon('trend')}${pct.toFixed(1)}%</span> <small>vs prior ${peak?'5 min':'hour'}</small>`;
  const inspect = state.mode==='detail' && !peak && (!device||state.id===0) ? action('peak','Investigate peak'+icon('arrow'),'link') : '';
  return `<section class="chart"><div class="chart-head"><div><h2>${device?'Source records':'Decoded records'}</h2><div class="total"><strong>${num(records)}</strong>${change}</div></div>
    <div class="legend"><span>Records/s</span><span>Prior ${peak?'5 min':'hour'}</span></div></div>
    ${plot(data)}
    <div class="chart-foot"><span>${gap?'Hatched gap · 4 min unknown':'1 min windows · UTC'}</span>${inspect}</div></section>`;
}
function metric(label,value) {
  return `<div class="metric"><dt>${label}</dt><dd>${value}</dd></div>`;
}
function health() {
  const {start,end,values,gap,peak} = windowData();
  const warn = state.health==='degraded';
  const status = warn?'Degraded':'Healthy';
  return `<section class="health"><div class="row"><h2>Collector</h2><span class="status ${warn?'warn':''}">${icon(warn?'alert':'check')}${status}</span></div>
    <div class="strip" aria-hidden="true">${values.map(v=>`<i class="${v===null?'lost':''}"></i>`).join('')}</div>
    <div class="ends"><span>${time(start)}</span><span>${values.filter(v=>v!==null).length} of ${end-start} windows</span><span>${time(end)}</span></div>
    <dl>${metric('Last receipt',time(end)+' UTC')}${metric('Datagrams',num(peak?8421:gap?43618:46590))}${metric('Datagrams missing templates',warn?'18':'0')}${metric('Invalid datagrams','0')}</dl>
    ${action('health','Collection details'+icon('arrow'),'link')}</section>`;
}
function identity(i) {
  const [name,address,symbol]=devices[i];
  return `<span class="identity"><span class="tile t${i}">${icon(symbol)}</span><span><b>${name}</b><small>${address}</small></span></span>`;
}
function shareBar(pct) {
  return `<span class="share"><span><i style="width:${pct}%"></i></span>${pct}%</span>`;
}
function ranking(all=false) {
  const {records,counts} = windowData();
  return `<section class="ranking"><div class="row"><h2>${all?'All sources':'Top sources'}</h2>${all?'<small>5 devices</small>':action('devices','All devices'+icon('arrow'),'link')}</div>
    <div class="rank labels"><span>Device</span><span>Share</span><span>Records ↓</span></div>
    ${devices.slice(0,all?5:4).map((_,i)=>action('device-'+i,identity(i)+shareBar(Math.round(counts[i]*100/records))+'<b>'+num(counts[i])+'</b>'+icon('right'),'rank')).join('')}
  </section>`;
}
function protocols() {
  const {records} = windowData();
  const segments = [['TCP',62],['UDP',31],['ICMP',5],['Other',2]];
  return `<section class="protocols"><h2>Protocols</h2>
    <div class="breakdown"><div class="ring" aria-hidden="true"><div><strong>62%</strong>TCP</div></div>
    <div class="key">${segments.map(([name,pct],i)=>`<div><i class="swatch s${i}"></i>${name}<b>${pct}%</b></div>`).join('')}</div></div>
    <p>Share of ${num(records)} ${state.view==='device'?'source':'decoded'} records</p></section>`;
}
function evidence() {
  return `<section><h2>Field coverage</h2><dl>${metric('IPv4','81%')}${metric('IPv6','20%')}${metric('VLAN','42%')}${metric('Interface','96%')}</dl><p>Share of decoded records. A record can include both address families.</p></section>
  <section><h2>Aggregate only</h2><p>Summary v1 contains counts. Device identities, protocols and individual flows are unavailable.</p>${action('settings','View demo options'+icon('arrow'),'link')}</section>`;
}
function overview() {
  return `<div class="grid">${chart()}${health()}${state.mode==='aggregate'?evidence():ranking()+protocols()}</div>`;
}
function detail() {
  const {records}=windowData();
  const peerCounts=[47,26,18,9].map(p=>Math.round(records*p/100));
  peerCounts[0]+=records-sum(peerCounts);
  const ipv6=state.id===3;
  return `<div class="grid">${chart()}<section class="profile">
    <div class="row"><h2>Device identity</h2>${icon(devices[state.id][2])}</div>
    <dl>${metric('Source',devices[state.id][1])}${metric('Address family',ipv6?'IPv6':'IPv4')}${metric('Name source',ipv6?'Inventory':'DHCP lease')}${metric('Confidence','High')}</dl>
    <p>Identity applies to this time range only.</p>${action('flows','View matching flows'+icon('arrow'),'primary')}</section>
    <section class="peers"><div class="row"><h2>Top peers</h2><small>By record count</small></div>
    <div class="rank labels"><span>Destination</span><span>Share</span><span>Records ↓</span></div>
    ${[47,26,18,9].map((pct,i)=>`<div class="rank"><b>${peer(i,ipv6)}</b>${shareBar(pct)}<b>${num(peerCounts[i])}</b></div>`).join('')}
    </section>${protocols()}</div>`;
}
const peer = (i,v6) => v6?'2001:db8:1::'+(i+1):peers[i];
// A small hand-picked sample of the peak. It never purports to be the full set.
const flows = [
  ['44:53',1,1,'TCP',443,24192],['44:17',0,2,'UDP',443,8730],
  ['43:58',3,2,'TCP',5223,2784],['43:17',2,0,'UDP',443,6518],
  ['42:59',0,0,'TCP',443,98452],['42:51',0,1,'TCP',443,72515],
  ['42:37',4,3,'UDP',53,132],['42:06',0,2,'TCP',443,41250],
  ['41:32',1,1,'TCP',443,4790],['40:06',2,1,'UDP',443,5623]
];
function investigation() {
  const {filter,protocol,range}=state;
  const rows = flows.filter(([,id,,p])=>(filter===null||id===filter)&&(protocol==='All'||protocol===p));
  return `<section class="investigation">
    <div class="row"><h2>Observed flows</h2><small>${rows.length} example${rows.length===1?'':'s'}</small></div>
    <div class="filters">${action('source',icon('filter')+(filter===null?'All sources':devices[filter][0])+icon('down'),'outline')}
    ${action('protocol',(protocol==='All'?'All protocols':protocol)+icon('down'),'outline')}${filter!==null||protocol!=='All'||range==='peak'?action('clear','Reset','link'):''}</div>
    ${range==='peak'?`<div class="notice">${icon('pulse')}<span><b>Peak at 13:42 UTC</b> · 1,284 records/s across all sources</span>${action('device-0','Studio Mac · 63% over 5 min'+icon('arrow'),'link')}</div>`:''}
    <div class="flow labels"><span>Time (UTC) ↓</span><span>Source</span><span>Destination</span><span>Protocol</span><span>Port</span><span>Octets</span></div>
    ${rows.map(([t,id,d,p,port,n])=>action('device-'+id,`<span>13:${t}</span>${identity(id)}<span>${peer(d,id===3)}</span><span class="proto ${p}">${p}</span><span>${port}</span><b>${num(n)}</b>${icon('right')}`,'flow')).join('')||'<p>No matching examples. Reset the filters to see all sources.</p>'}
    <p>Selected synthetic records only. Sampling is unknown. Choose a row to inspect its source.</p></section>`;
}
function empty() {
  const unavailable=state.mode==='aggregate' && state.view!=='overview' && state.health!=='empty';
  return `<section class="empty">${icon(unavailable?'devices':'pulse')}
    <h2>${unavailable?'Aggregate data only':'No windows received'}</h2>
    <p>${unavailable?'Summary v1 has no endpoint identities or flow records. Check collector health on the overview.':'The selected period has no observations. Check the export destination and listener before interpreting activity.'}</p>
    ${unavailable?action('overview','Back to overview','primary'):action('settings','Change demo state','primary')}</section>`;
}
function viewContent(view) {
  switch (view) {
    case 'investigate': return investigation();
    case 'devices': return ranking(true);
    case 'device': return detail();
    default: return overview();
  }
}
function render(focus) {
  const {study,theme,mode,health,view,id} = state;
  document.body.className=study+' '+theme;
  $('header').innerHTML=navigation();
  const title={overview:'Network overview',devices:'Devices',investigate:'Investigation',device:devices[id][0]}[view];
  const blocked=mode==='aggregate' && view!=='overview';
  const crumb=view==='device'&&!blocked?action('devices','Devices','link')+icon('right'):'';
  const banner=health==='degraded'?`<div class="notice warn">${icon('alert')}<span><b>Partial data.</b> 18 datagrams referenced unknown templates. ${windowData().gap?'Four windows are missing.':''}</span>${action('health','Check collector','link')}</div>`:'';
  const content = health==='empty'||blocked ? empty() : banner+viewContent(view);
  $('main').innerHTML=heading(blocked?'Aggregate mode':title,crumb)+content+
    '<footer>Observed records only · Sampling unknown<span>IPFIX · '+(mode==='aggregate'?'Summary v1':'Synthetic detail')+'</span></footer>';
  if(focus==='main') { $('main').focus({preventScroll:true}); window.scrollTo(0,0); }
  else if(focus) ($('[data-action="'+focus+'"]')||$('main')).focus({preventScroll:true});
}
function options(label,key,items) {
  return '<fieldset><legend>'+label+'</legend>'+items.map(([value,text])=>
    `<button data-option="${key}" data-value="${value}" aria-pressed="${state[key]===value}">${text}</button>`).join('')+'</fieldset>';
}
function show(key, trigger) {
  const triggers = () => document.querySelectorAll('[data-action="'+key+'"]');
  const index = Array.from(triggers()).indexOf(trigger);
  // Settings may rebuild the header, detaching the original opener.
  panel.onclose = () => (triggers()[index] || triggers()[0])?.focus({preventScroll:true});
  const {peak,gap}=windowData();
  const menus = {
    settings:['Design settings',
      options('Visual study','study',[['current','Current'],['ledger','Ledger']])+
      options('Theme','theme',[['light','Light'],['dark','Dark']])+
      options('Data profile','mode',[['detail','Synthetic detail'],['aggregate','Aggregate only']])+
      options('Collector','health',[['healthy','Healthy'],['degraded','Degraded'],['empty','Empty']])+
      '<p>Frozen synthetic data. No network or device access.</p>'],
    range:['Time range',options('December 1, 2026 · UTC','range',[['hour','13:00–14:00'],['peak','13:40–13:45']])],
    source:['Source',options('Filter by device','filter',[[null,'All sources'],...devices.map(([name],i)=>[i,name])])],
    protocol:['Protocol',options('Filter by protocol','protocol',['All','TCP','UDP'].map(p=>[p,p]))],
    health:['Collection details',`<p>${state.health==='degraded'?'18 datagrams contained sets without a known template. Check template refresh and sender port stability.':'All expected windows arrived. No invalid datagrams or missing templates were reported.'}</p>
      ${gap?'<p>13:29–13:33 UTC has no windows. This gap alone cannot establish a restart.</p>':''}
      <p>Last receipt in this ${peak?'five-minute window':'hour'} ended at ${peak?'13:45':'14:00'} UTC. Loss before receipt is unknown.</p>`]
  };
  const [title,body]=menus[key];
  panel.innerHTML='<div class="row"><h2 id="panel-title">'+title+'</h2>'+tool('close','Close','close')+'</div>'+body+action('close','Done','primary');
  panel.showModal();
}
document.addEventListener('click',event=>{
  const el=event.target.closest('button');
  if(!el) return;
  const {option,value,action:key}=el.dataset;
  if(option){
    state[option]=option==='filter'?JSON.parse(value):value;
    if(option==='mode'||option==='study'||option==='health'){
      state.view='overview'; state.filter=null; state.protocol='All'; state.range='hour';
    }
    if(['filter','protocol','range'].includes(option)){
      panel.close(); render(option==='filter'?'source':option);
    }else{
      el.closest('fieldset').querySelectorAll('button').forEach(b=>b.setAttribute('aria-pressed',String(b===el)));
      render();
    }
    return;
  }
  if(key==='close'){panel.close();return;}
  if(['settings','health','range','source','protocol'].includes(key)){show(key,el);return;}
  if(key==='theme'){state.theme=state.theme==='light'?'dark':'light';render('theme');return;}
  if(key==='clear'){state.filter=null;state.protocol='All';state.range='hour';render('source');return;}
  if(!key) return;
  if(key.startsWith('device-')){
    const id=devices.findIndex((_,i)=>key==='device-'+i);
    if(id<0) return;
    state.id=id;state.view='device';
  }
  else if(key==='peak'||key==='flows'){
    state.filter=state.view==='device'?state.id:null;
    state.protocol='All';state.view='investigate';
    if(key==='peak')state.range='peak';
  }else if(['overview','devices','investigate'].includes(key)) state.view=key;
  else return;
  render('main');
});

matchMedia('(max-width: 600px)').addEventListener('change',()=>render());
render();
