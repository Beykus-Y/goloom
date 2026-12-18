// Display exactly the read-only, operator-installed catalog supplied to tools.
// In particular, expanding a guide never invokes it or starts a chat run.
export async function mountSkills(box,{api, renderMarkdown, errorText}) {
  const el=(tag,cls,text)=>{
    const node=box.ownerDocument.createElement(tag);
    if(cls) node.className=cls;
    if(text!=null) node.textContent=text;
    return node;
  };
  const title=el('h3',null,'Навыки агента');
  const help=el('p','muted','Это инструкции, установленные для GoLoom. Откройте навык, чтобы увидеть тот же текст, который может прочитать агент.');
  const list=el('div','skill-list');
  const status=el('p','feedback','Загрузка навыков…');
  status.setAttribute('role','status');
  box.replaceChildren(title,help,status,list);
  try {
    const skills=await api('/skills');
    if (!Array.isArray(skills)) throw new Error('Invalid catalog');
    status.textContent=skills.length ? '' : 'Установленных навыков пока нет.';
    for(const skill of skills){
      const item=el('details','skill-card'), summary=el('summary','skill-heading');
      const heading=el('span','skill-title',skill.title||skill.name);
      summary.append(heading,el('code','skill-id',skill.name));
      if(skill.description) summary.append(el('span','skill-summary',skill.description));
      const body=el('div','skill-guide message-body');
      item.append(summary,body); list.append(item);
      let loaded=false, loading=false;
      async function load(){
        if(!item.open||loaded||loading) return;
        loading=true;
        body.setAttribute('aria-busy','true');
        body.textContent='Загрузка инструкции…';
        try{
          const doc=await api('/skills/'+encodeURIComponent(skill.name));
          if(typeof doc?.body!=='string') throw new Error('Invalid guide');
          // Same no-images/no-HTML sanitizer used for chat messages.
          body.innerHTML=renderMarkdown(doc.body); loaded=true;
        }catch(e){
          const retry=el('button','button','Повторить');
          retry.type='button'; retry.addEventListener('click',load);
          body.replaceChildren(el('p','feedback','Не удалось открыть навык. '+errorText(e)),retry);
        }finally{loading=false;body.removeAttribute('aria-busy');}
      }
      item.addEventListener('toggle',load);
    }
  } catch(e) {
    status.dataset.kind='error';
    status.textContent='Не удалось загрузить каталог. '+errorText(e);
    const retry=el('button','button','Повторить');
    retry.type='button'; retry.onclick=()=>mountSkills(box,{api,renderMarkdown,errorText});
    list.append(retry);
  }
}
