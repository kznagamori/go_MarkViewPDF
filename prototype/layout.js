(async () => {
  const post = data => chrome.webview.postMessage(JSON.stringify(data));
  try {
    const source = document.getElementById('source');
    const nodes = [...source.children];
    const split = nodes.find(node => node.matches('h2') && node.textContent.trim() === '配布手順');
    if (!split) throw Error('改ページする見出し「配布手順」がありません');
    const fragments = [...source.querySelectorAll('a[href^="#"]')];
    const byID = new Map([...source.querySelectorAll('[id]')].map(el => [el.id, el]));
    for (const link of fragments) {
      const raw = link.getAttribute('href').slice(1);
      let decoded = raw;
      try { decoded = decodeURIComponent(raw); } catch {}
      let target;
      for (const candidate of new Set([raw, decoded])) {
        target = byID.get('user-content-' + candidate) || (candidate.startsWith('user-content-') && byID.get(candidate));
        if (target) break;
      }
      if (!target) throw Error('リンク先を特定できません: ' + raw);
      link.setAttribute('href', '#' + target.id);
    }
    const sheets = [document.createElement('section'), document.createElement('section')];
    let index = 0;
    for (const sheet of sheets) {
      sheet.className = 'sheet markdown-body';
      document.body.append(sheet);
    }
    for (const node of nodes) {
      if (node === split) index = 1;
      sheets[index].append(node);
    }
    source.remove();
    await document.fonts.ready;
    // Force a layout after the print styles and fonts have taken effect.
    const graphemes = new Intl.Segmenter('und', {granularity:'grapheme'});
    function measureCode(el, sheet) {
      const lines = [[]];
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      for (let node; (node = walker.nextNode());) {
        for (const {segment, index} of graphemes.segment(node.data)) {
          if (segment === '\n') { lines.push([]); continue; }
          range.setStart(node, index);
          range.setEnd(node, index + segment.length);
          const box = range.getBoundingClientRect();
          const line = lines.at(-1);
          const top = (box.top-sheet.top)*.75, bottom = (box.bottom-sheet.top)*.75;
          let row = line.at(-1);
          if (!row || Math.abs(top-row.top) > (bottom-top)/2) {
            row = {top, bottom, chars:[]};
            line.push(row);
          }
          row.chars.push({text:segment, left:(box.left-sheet.left)*.75, right:(box.right-sheet.left)*.75});
        }
      }
      return {source:el.textContent, rows:lines.reduce((sum,line)=>sum+line.length,0), lines};
    }
    const pages = sheets.map((sheet, i) => {
      const rect = sheet.getBoundingClientRect();
      const heightMM = Math.max(297, Math.ceil(rect.height * 25.4 / 96 * 10) / 10);
      const headings = [...sheet.querySelectorAll('h1,h2,h3,h4,h5,h6')].map(h => ({
        id:h.id, title:h.textContent, level:Number(h.tagName[1]),
        top:(h.getBoundingClientRect().top-rect.top)*.75, lineHeight:parseFloat(getComputedStyle(h).lineHeight)*.75
      }));
      const links = [...sheet.querySelectorAll('a[href^="#"]')].flatMap(a => [...a.getClientRects()].map(r => ({
        target:a.getAttribute('href').slice(1), x:(r.x-rect.x)*.75, y:(r.y-rect.y)*.75, w:r.width*.75, h:r.height*.75
      })));
      const code = [...sheet.querySelectorAll('pre code')].map(el => measureCode(el, rect));
      const name = 'sheet' + i;
      const rule = document.createElement('style');
      rule.textContent = '@page ' + name + ' { size: 210mm ' + heightMM + 'mm; margin: 0; }';
      document.head.append(rule);
      sheet.style.page = name;
      return {number:i+1, widthMM:210, heightMM, contentHeight:rect.height*25.4/96, headings, links, code};
    });
    post({pages});
  } catch(err) { post({error:String(err)}); }
})()
