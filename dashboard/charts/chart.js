// Input is a sequence of validated, non-overlapping summary or query windows.
const FlowChart = (() => {
  'use strict';
  let serial = 0;

  // The collector emits RFC3339Nano. Date.parse alone drops the fractional
  // millisecond, which can make adjacent Go windows appear to overlap.
  function endTime(row) {
    if (row.end_utc == null) return row.end;
    const fraction = /\.(\d+)/.exec(row.end_utc)?.[1] || '';
    return Date.parse(row.end_utc) + Number('0.' + fraction.slice(3));
  }

  function windows(rows) {
    const result = [];
    let last;
    for (const row of rows) {
      const end = endTime(row);
      let start = end - row.seconds * 1000;
      // Correct only floating point overlap within one epoch timestamp ULP.
      if (start < last && last-start <= Math.abs(last)*Number.EPSILON) start = last;
      const rate = row.records / row.seconds;
      if ((row.schema != null && row.schema !== 1) || !Number.isFinite(end) || !Number.isFinite(start) || start >= end ||
          !Number.isFinite(new Date(end).getTime()) || !Number.isFinite(new Date(start).getTime()) ||
          !Number.isFinite(row.seconds) || !Number.isSafeInteger(row.records) || row.records < 0 ||
          !Number.isFinite(rate) || start < last ||
          (row.prior != null && (!Number.isFinite(row.prior) || row.prior < 0))) {
        throw new RangeError('Expected ordered, non-overlapping chart windows with valid counts and durations');
      }
      if (start > last) result.push({start:last, end:start, gap:true, seconds:(start-last)/1000});
      result.push({start, end, seconds:row.seconds, records:row.records, rate,
        prior:row.prior, partial:row.partial, sampled:row.sampled});
      last = end;
    }
    return result;
  }

  function status(p) {
    if (p.gap) return 'Missing';
    const labels = [p.partial && 'Partial', p.sampled && 'Sampled', p.records === 0 && 'Zero'];
    return labels.filter(Boolean).join(' · ') || 'Observed';
  }

  // Trace bucket centers. Extend each run to the edges of its covered interval,
  // including isolated buckets. Each missing value terminates the current run.
  function trace(rows, field, x, y, floor) {
    let path = '';
    rows.forEach((p, i) => {
      if (p[field] == null) return;
      const height = y(p[field]);
      if (rows[i-1]?.[field] == null) {
        path += 'M' + x(p.start) + ',' + (floor ?? height) + 'V' + height;
      }
      path += 'L' + x((p.start+p.end)/2) + ',' + height;
      if (rows[i+1]?.[field] == null) {
        path += 'H' + x(p.end);
        if (floor != null) path += 'V' + floor + 'Z';
      }
    });
    return path;
  }

  function mount(root, rows, title = 'Decoded records') {
    const all = windows(rows);
    const fmt = FlowUI.format;
    const id = 'fc' + ++serial;
    const time = ms => new Date(ms).toISOString().replace('T',' ').replace(/(\.000)?Z$/, ' UTC');
    const rate = n => n == null ? 'Unknown' : fmt.rate(n);
    const describe = p => [time(p.start), time(p.end), fmt.count(p.records),
      rate(p.rate), rate(p.prior), status(p)];
    const pageSize = 12;
    let lo = 0, hi = all.length-1, cursor, anchor = null, drag = null, page = 0;
    let width, x, y;
    const find = selector => root.querySelector(selector);
    root.innerHTML = `
      <div class="fw-card fc">
        <div class="fw-row fw-row--between">
          <div><h2></h2><div class="fw-total"></div></div>
          <div class="fw-row fc-key"><span>Observed · records/s</span><span>Prior period</span></div>
        </div>
        <p class="fw-muted fc-date"></p>
        <div class="fc-plot" tabindex="0" role="slider" aria-label="Inspect record rate" aria-describedby="${id}-help">
          <svg aria-hidden="true"></svg>
        </div>
        <div class="fw-row fw-row--between fc-coverage"><b>Window coverage</b><span></span></div>
        <div class="fc-read fw-row fw-row--between"><div><b></b><p></p></div><div><strong></strong><p></p></div></div>
        <div class="fw-row fw-row--between">
          <p class="fw-muted fc-help" id="${id}-help">Drag to zoom. Tap or use arrows to inspect. Press Enter at each end to zoom, Esc to reset.</p>
          <div class="fw-row"><button type="button" class="fw-button fc-start">Start selection</button><button type="button" class="fw-button fc-reset">Reset</button></div>
        </div>
        <div role="status" class="fw-sr"></div>
        <details>
          <summary>Window data</summary>
          <div class="fw-table-wrap" role="region" aria-label="Window data" tabindex="0">
            <table class="fw-table" data-density="compact">
              <caption class="fw-sr"></caption>
              <thead><tr>${['Start (UTC)','End (UTC)','Records','Observed','Prior period','Evidence'].map(s=>'<th scope="col">'+s+'</th>').join('')}</tr></thead>
              <tbody></tbody>
            </table>
          </div>
          <div class="fw-row"><button type="button" class="fw-button fc-prev">Previous</button><span aria-live="polite"></span><button type="button" class="fw-button fc-next">Next</button></div>
        </details>
      </div>`;
    const plot = find('.fc-plot');
    const svg = find('svg');
    const select = find('.fc-start');
    const reset = find('.fc-reset');
    const details = find('details');
    find('h2').textContent = title;
    find('caption').textContent = title;
    if (!all.length) {
      find('.fc').replaceChildren(find('h2'), 'No windows received');
      return {destroy:()=>root.replaceChildren()};
    }

    function table() {
      if (!details.open) return;
      const first = lo + page*pageSize;
      const end = Math.min(first+pageSize, hi+1);
      const body = find('tbody');
      body.replaceChildren();
      for (const p of all.slice(first,end)) {
        const tr = body.insertRow();
        describe(p).forEach((value,i)=>{
          const cell = document.createElement(i ? 'td' : 'th');
          if (!i) cell.scope = 'row';
          cell.textContent = value;
          tr.append(cell);
        });
      }
      find('details span').textContent = (first-lo+1)+'–'+(end-lo)+' of '+(hi-lo+1);
      find('.fc-prev').disabled = page===0;
      find('.fc-next').disabled = end>hi;
    }
    details.ontoggle = table;
    find('.fc-prev').onclick = () => { page--; table(); };
    find('.fc-next').onclick = () => { page++; table(); };

    const height = 224;
    function draw() {
      width = Math.max(160, plot.clientWidth);
      const visible = all.slice(lo,hi+1);
      const start = all[lo].start, end = all[hi].end;
      const span = end-start;
      let total = 0n, maximum = 0, missing = 0, partial = 0;
      for (const p of visible) {
        if (p.gap) { missing++; continue; }
        total += BigInt(p.records);
        maximum = Math.max(maximum,p.rate,p.prior ?? 0);
        if (p.partial) partial++;
      }
      const step = 10 ** Math.floor(Math.log10(maximum || 1));
      const cap = Math.ceil((maximum || 1)/step*2)*step/2;
      const ticks = Array.from({length:5},(_,i)=>cap*i/4);
      const label = n => n && (n>=100000 || n<0.01) ? n.toExponential(1) :
        n.toLocaleString('en-US',{maximumFractionDigits:3});
      const left = 10 + Math.max(...ticks.map(n=>label(n).length))*7;
      const right = width-4;
      x = t => +(left+(t-start)/span*(right-left)).toFixed(3);
      y = v => +(height - v/cap*(height-20)).toFixed(3);
      find('.fw-total').textContent = missing===visible.length ? 'Unknown' : fmt.count(total);
      find('.fc-date').textContent = time(start)+' – '+time(end);
      find('.fc-key span:last-child').hidden = !visible.some(p=>p.prior!=null);
      find('.fc-coverage span').textContent = (visible.length-missing)+' windows · '+missing+' gaps · '+partial+' partial';
      plot.setAttribute('aria-valuemin',lo+1);
      plot.setAttribute('aria-valuemax',hi+1);
      reset.disabled = lo===0 && hi===all.length-1 && anchor===null;
      const grid = ticks.map(n=>`<path class="fc-grid" d="M${left},${y(n)}H${right}"/>
        <text x="${left-8}" y="${y(n)+4}" text-anchor="end">${label(n)}</text>`).join('');
      const room = Math.max(1,Math.floor((right-left)/90));
      const count = [12,10,8,6,5,4,3,2,1].find(n =>
        n<=room && (span<3600000 || span%(n*(span>86400000 ? 86400000 : 60000))===0)) || 1;
      const labels = Array.from({length:count+1},(_,i)=>{
        const t = start + span*i/count;
        const stamp = time(t);
        const text = span>86400000 ? stamp.slice(5,10) :
          span>=3600000 ? stamp.slice(11,16) : stamp.slice(11,-4);
        return `<text y="249" x="${x(t)}" text-anchor="${i===0?'start':i===count?'end':'middle'}">${text}</text>`;
      }).join('');
      const bands = visible.map(p=>{
        const w = Math.max(1,x(p.end)-x(p.start));
        const bar = p.gap ? 'url(#'+id+'-gap)' : p.partial ? 'var(--fw-warn)' : 'var(--fw-observed)';
        return (p.gap ? `<rect x="${x(p.start)}" y="20" width="${w}" height="204" fill="${bar}"/>`:'')+
          `<rect x="${x(p.start)}" y="266" width="${w>4?w-1:w}" height="${p.partial?6:12}" rx="1" fill="${bar}"/>`;
      }).join('');
      svg.innerHTML = `<defs>
        <linearGradient id="${id}-wash" x2="0" y2="1"><stop stop-color="var(--fw-observed)" stop-opacity=".3"/>
          <stop offset="1" stop-color="var(--fw-observed)" stop-opacity=".02"/></linearGradient>
        <pattern id="${id}-gap" width="7" height="7" patternUnits="userSpaceOnUse">
          <path d="M0 7L7 0" stroke="var(--fw-control)"/></pattern></defs>
        ${grid}${labels}${bands}
        <path d="${trace(visible,'rate',x,y,height)}" fill="url(#${id}-wash)"/>
        <path class="fc-line" d="${trace(visible,'rate',x,y)}"/>
        <path class="fc-line fc-prior" d="${trace(visible,'prior',x,y)}"/>
        <g class="fc-marker"></g>`;
      inspect(cursor);
    }
    function inspect(i) {
      cursor = Math.min(hi,Math.max(lo,i));
      const p = all[cursor];
      const mid = x((p.start+p.end)/2);
      let marker = '';
      if (anchor!==null) {
        const a = x(all[Math.min(cursor,anchor)].start);
        const b = x(all[Math.max(cursor,anchor)].end);
        marker = `<rect x="${a}" y="20" width="${b-a}" height="204" fill="var(--fw-focus)" opacity=".2"/>`;
      }
      marker += `<path class="fc-guide" d="M${mid} 14V224M${mid} 266V278"/>`;
      if (!p.gap) marker += `<circle cx="${mid}" cy="${y(p.rate)}" r="5"/>`;
      find('.fc-marker').innerHTML = marker;
      plot.setAttribute('aria-valuenow',cursor+1);
      plot.setAttribute('aria-valuetext',describe(p).join(', '));
      find('.fc-read b').textContent = time(p.start);
      find('.fc-read p').textContent = status(p)+' · '+(p.seconds<1 ? p.seconds+' s' : fmt.duration(p.seconds));
      find('.fc-read strong').textContent = rate(p.rate);
      find('.fc-read div:last-child p').textContent = 'Prior · '+rate(p.prior);
      select.textContent = anchor===null ? 'Start selection' : 'Zoom to selection';
      reset.disabled = !lo && hi===all.length-1 && anchor===null;
    }
    function range(a,b) {
      lo = Math.min(a,b);
      hi = Math.max(a,b);
      page = 0;
      anchor = drag = null;
      cursor = lo;
      for (let i=lo;i<=hi;i++) {
        if ((all[i].rate??-1) > (all[cursor].rate??-1)) cursor = i;
      }
      draw();
      table();
      find('[role=status]').textContent = find('.fc-date').textContent;
    }
    function choose() {
      plot.focus({preventScroll:true});
      if (anchor===null) {
        anchor = cursor;
        inspect(cursor);
        find('[role=status]').textContent = 'Selection started. Move to another point and press Enter.';
      } else range(anchor,cursor);
    }
    select.onclick = choose;
    reset.onclick = () => { plot.focus({preventScroll:true}); range(0,all.length-1); };
    plot.onkeydown = e => {
      const keys = {ArrowLeft:cursor-1, ArrowRight:cursor+1, ArrowDown:cursor-1,
        ArrowUp:cursor+1, Home:lo, End:hi, PageUp:cursor+10, PageDown:cursor-10};
      if (Object.hasOwn(keys,e.key)) inspect(keys[e.key]);
      else if (e.key==='Enter' || e.key===' ') choose();
      else if (e.key==='Escape') range(0,all.length-1);
      else return;
      e.preventDefault();
    };
    function point(e) {
      const px = e.clientX - plot.getBoundingClientRect().left;
      let a = lo, b = hi;
      while (a<b) {
        const m = (a+b)>>1;
        if (x(all[m].end)<=px) a=m+1;
        else b=m;
      }
      return a;
    }
    plot.onpointerdown = e => {
      if (!e.isPrimary || e.button!==0) return;
      plot.focus({preventScroll:true});
      plot.setPointerCapture(e.pointerId);
      drag = {index:point(e), x:e.clientX, previous:anchor, moving:false};
      inspect(drag.index);
    };
    plot.onpointermove = e => {
      if (!e.isPrimary || (!drag && e.pointerType==='touch')) return;
      if (drag && Math.abs(e.clientX-drag.x)>6) {
        drag.moving = true;
        anchor = drag.index;
      }
      inspect(point(e));
    };
    plot.onpointerup = e => {
      if (!drag || !e.isPrimary) return;
      if (drag.moving) range(drag.index,point(e));
      drag = null;
    };
    plot.onpointercancel = () => {
      if (drag) anchor = drag.previous;
      drag = null;
      inspect(cursor);
    };
    range(lo,hi);
    const observer = new ResizeObserver(()=>{ if (width!==plot.clientWidth) draw(); });
    observer.observe(plot);
    return {destroy() { observer.disconnect(); root.replaceChildren(); }};
  }
  return {mount, windows, trace};
})();
if (typeof module !== 'undefined') module.exports = FlowChart;
