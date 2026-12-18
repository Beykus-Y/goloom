import {api} from './api.js';
import {errorText} from './errors.js';

export const roleText = role => ({owner:'Владелец',admin:'Администратор',user:'Пользователь'})[role] ?? 'Пользователь';
const el = (tag,text,cls) => {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  if (cls) node.className = cls;
  return node;
};
const action = (label,fn,cls='button quiet') => {
  const b=el('button',label,cls);
  b.type='button';
  b.onclick=fn;
  return b;
};
const feedback = (node,text='',error=false) => {
  node.textContent=text;
  node.dataset.kind=error?'error':'';
};
const notice = () => {
  const n=el('p','','feedback');
  n.setAttribute('aria-live','polite');
  return n;
};
const apiId = id => encodeURIComponent(id);
const readArray = value => Array.isArray(value)?value:[];
const fmt = value => {
  if (!value) return '—';
  const date=new Date(value);
  return Number.isFinite(date.valueOf())?new Intl.DateTimeFormat('ru-RU',{dateStyle:'medium',timeStyle:'short'}).format(date):'—';
};
const stateName = state => ({
  idle:'Ожидание',queued:'В очереди',checking:'Проверяем',updating:'Обновляем',up_to_date:'Установлена последняя версия',
  updated:'Обновлено',failed:'Ошибка',unknown:'Неизвестно',
})[state] ?? 'Неизвестно';
const busyState = state => ['queued','checking','updating'].includes(state);

export function mountAdmin(page,{role,userId}) {
  if (role !== 'owner' && role !== 'admin') return;
  const owner=role==='owner';
  page.replaceChildren(el('h1','Админка'));
  const nav=el('nav',null,'tabs');
  nav.setAttribute('aria-label','Разделы админки');
  const content=el('div',null,'admin-content');
  page.append(nav,content);
  const tabs={users:['Пользователи',users],invites:['Приглашения',invites],update:['Обновление',update]};
  if (owner) tabs.grants=['Доступ к моделям',grants];
  const views=new Map();
  for (const [name,[label,render]] of Object.entries(tabs)) {
    const b=action(label,()=>{
      for (const current of nav.querySelectorAll('button')) current.removeAttribute('aria-current');
      b.setAttribute('aria-current','page');
      const area=el('div',null,'admin-pane');
      content.replaceChildren(area);
      render(area);
    },'tab');
    b.dataset.adminTab=name;
    views.set(name,b);
    nav.append(b);
  }
  views.get('users').click();

  function pane(area,title,description) {
    const key=notice();
    const list=el('div',null,'admin-list');
    area.append(el('h2',title),el('p',description,'muted'),key,list);
    return {key,list};
  }
  async function load(area,key,fn) {
    try {
      if (area.isConnected) await fn();
    } catch (e) {
      if (area.isConnected) feedback(key,errorText(e),true);
    }
  }
  async function mutate(area,key,button,fn) {
    if (!area.isConnected || area.dataset.pending==='true') return;
    area.dataset.pending='true';
    if (button) button.disabled=true;
    try {
      await fn();
    } catch (e) {
      if (area.isConnected) feedback(key,errorText(e),true);
    } finally {
      delete area.dataset.pending;
      if (button?.isConnected) button.disabled=false;
    }
  }
  function card(title,subtitle) {
    const block=el('article',null,'admin-card');
    const info=el('div',null,'admin-card-info');
    info.append(el('strong',title),el('small',subtitle,'muted'));
    const controls=el('div',null,'admin-actions');
    block.append(info,controls);
    return {block,controls};
  }

  async function users(area) {
    const {key,list}=pane(area,'Пользователи','Управляйте ролями, доступом и активными сеансами.');
    async function refresh() {
      const entries=readArray(await api('/admin/users'));
      if (!area.isConnected) return;
      list.replaceChildren();
      for (const entry of entries) {
        const {id,email,role:entryRole,blocked}=entry;
        const {block,controls}=card(email,roleText(entryRole)+(blocked?' · Заблокирован':' · Активен')+(id===userId?' · Вы':''));
        if (entry.created_at) block.firstChild.append(el('small','Регистрация: '+fmt(entry.created_at),'muted'));
        list.append(block);
        const manageable=id!==userId && entryRole!=='owner' && (owner || entryRole==='user');
        if (!manageable) continue;
        const url='/admin/users/'+apiId(id);
        const save=(value,b,done)=>mutate(area,key,b,async()=>{
          await api(url,{method:'PATCH',body:value});
          await refresh();
          if (area.isConnected) feedback(key,done);
        });
        if (owner) {
          const label=el('label','Роль','admin-role');
          const select=el('select');
          select.setAttribute('aria-label','Роль пользователя '+email);
          select.add(new Option('Пользователь','user'));
          select.add(new Option('Администратор','admin'));
          select.value=entryRole;
          const apply=action('Сохранить роль',()=>{
            if (select.value!==entryRole && confirm('Изменить роль для '+email+'?')) save({role:select.value},apply,'Роль изменена.');
          });
          apply.disabled=true;
          select.onchange=()=>{apply.disabled=select.value===entryRole;};
          label.append(select);
          controls.append(label,apply);
        }
        const blockButton=action(blocked?'Разблокировать':'Заблокировать',()=>{
          if (confirm((blocked?'Восстановить доступ для ':'Заблокировать доступ для ')+email+'?')) {
            save({blocked:!blocked},blockButton,blocked?'Доступ восстановлен.':'Пользователь заблокирован.');
          }
        });
        const reset=action('Сбросить сеансы',()=>{
          if (!confirm('Завершить все сеансы пользователя '+email+'?')) return;
          mutate(area,key,reset,async()=>{
            await api(url+'/reset-sessions',{method:'POST'});
            if (area.isConnected) feedback(key,'Сеансы завершены.');
          });
        });
        controls.append(blockButton,reset);
      }
      if (!entries.length) list.append(el('p','Нет пользователей.','muted'));
    }
    await load(area,key,refresh);
  }

  async function invites(area) {
    const {key,list}=pane(area,'Приглашения','Приглашения позволяют зарегистрироваться без открытой регистрации. Пустое поле снимает соответствующее ограничение. Код виден только сразу после создания.');
    const form=el('form',null,'settings-form admin-form');
    form.innerHTML=`<label>Роль <select name="role"><option value="user">Пользователь</option>${owner?'<option value="admin">Администратор</option>':''}</select></label>
      <label>Срок действия, часов <input name="hours" type="number" placeholder="Без срока" min="1" max="720"></label>
      <label>Лимит регистраций <input name="max_uses" type="number" value="1" placeholder="Без лимита" min="1" max="100"></label>
      <div><button type="submit" class="button primary">Создать приглашение</button></div>`;
    const revealed=el('div',null,'admin-revealed');
    area.insertBefore(form,key);
    area.insertBefore(revealed,key);
    function showCode(result) {
      revealed.replaceChildren();
      if (!result.code) return;
      const link=new URL('/',location.origin);
      link.hash='invite='+encodeURIComponent(result.code);
      const code=el('input');
      code.setAttribute('aria-label','Код приглашения');
      code.readOnly=true;
      code.value=result.code;
      const url=el('input');
      url.setAttribute('aria-label','Ссылка для регистрации');
      url.readOnly=true;
      url.value=link.toString();
      const copy=action('Копировать ссылку',async()=>{
        try {
          await navigator.clipboard.writeText(url.value);
          if (area.isConnected) feedback(key,'Ссылка скопирована.');
        } catch { url.focus(); url.select(); feedback(key,'Скопируйте выделенную ссылку.'); }
      });
      const codeLabel=el('label','Код'), linkLabel=el('label','Ссылка');
      codeLabel.append(code); linkLabel.append(url);
      revealed.append(el('strong','Приглашение создано'),codeLabel,linkLabel,copy);
    }
    form.onsubmit=event=>{
      event.preventDefault();
      const role=form.elements.role.value;
      const body={role};
      if (form.elements.hours.value) body.expires_in_hours=Number(form.elements.hours.value);
      if (form.elements.max_uses.value) body.max_uses=Number(form.elements.max_uses.value);
      mutate(area,key,event.submitter,async()=>{
        const result=await api('/admin/invites',{method:'POST',body});
        if (!area.isConnected) return;
        feedback(key);
        showCode(result);
        await refresh();
      });
    };
    async function refresh() {
      const entries=readArray(await api('/admin/invites'));
      if (!area.isConnected) return;
      list.replaceChildren();
      for (const entry of entries) {
        const expired=entry.expires_at && new Date(entry.expires_at).valueOf()<=Date.now();
        const used=Number(entry.uses ?? (entry.used_at ? 1 : 0));
        const exhausted=entry.max_uses!=null && used>=entry.max_uses;
        const active=!entry.revoked_at && !expired && !exhausted;
        const status=entry.revoked_at?'Отозвано':expired?'Истекло':exhausted?'Лимит исчерпан':'Активно';
        const {block,controls}=card(roleText(entry.role),status+' · '+(entry.expires_at ? 'до '+fmt(entry.expires_at) : 'без срока'));
        block.firstChild.append(el('small','Использовано: '+used+(entry.max_uses==null?' · без лимита':' из '+entry.max_uses),'muted'));
        if (entry.created_at) block.firstChild.append(el('small','Создано: '+fmt(entry.created_at),'muted'));
        const registrants=readArray(entry.registrations);
        if (registrants.length) {
          const details=el('details',null,'admin-registrations');
          details.append(el('summary','Регистрации · '+used));
          const people=el('ul');
          const seen=new Set();
          const appendPerson=person=>{
            if (seen.has(person.user_id)) return;
            seen.add(person.user_id);
            people.append(el('li',(person.email??'Пользователь')+' · '+fmt(person.registered_at)));
          };
          registrants.forEach(appendPerson);
          details.append(people);
          if (used>registrants.length) {
            let offset=registrants.length;
            const more=action('Показать ещё',()=>mutate(area,key,more,async()=>{
              const batch=readArray(await api('/admin/invites/'+apiId(entry.id)+'/registrations?offset='+offset));
              if (!area.isConnected) return;
              batch.forEach(appendPerson); offset+=batch.length;
              if (offset>=used||batch.length<100) more.remove();
            }));
            details.append(more);
          }
          block.firstChild.append(details);
        } else if (entry.used_at) {
          block.firstChild.append(el('small','Последняя регистрация: '+fmt(entry.used_at)+(entry.used_by_email?' · '+entry.used_by_email:''),'muted'));
        }
        if (active && (owner || entry.role==='user')) {
          const revoke=action('Отозвать',()=>{
            if (!confirm('Отозвать это приглашение?')) return;
            mutate(area,key,revoke,async()=>{
              await api('/admin/invites/'+apiId(entry.id),{method:'DELETE'});
              if (area.isConnected) {
                revealed.replaceChildren();
                feedback(key,'Приглашение отозвано.');
              }
              await refresh();
            });
          });
          controls.append(revoke);
        }
        list.append(block);
      }
      if (!entries.length) list.append(el('p','Приглашений пока нет.','muted'));
    }
    await load(area,key,refresh);
  }

  async function grants(area) {
    if (!owner) return;
    const {key,list}=pane(area,'Общие провайдеры','Дайте пользователю доступ к модели отдельно от учётных данных. API-ключ не передаётся, но запросы расходуют вашу квоту.');
    const form=el('form',null,'settings-form admin-form');
    form.innerHTML=`<label>Провайдер <select name="provider" required></select></label>
      <label>Получатель <select name="user" required></select></label>
      <label>Срок действия, часов <input name="hours" type="number" placeholder="Без срока" min="1" max="720"></label>
      <div><button type="submit" class="button primary" disabled>Выдать доступ</button></div>`;
    area.insertBefore(form,key);
    form.onsubmit=event=>{
      event.preventDefault();
      const provider_id=form.elements.provider.value;
      const user_id=form.elements.user.value;
      const body={provider_id,user_id};
      if (form.elements.hours.value) body.expires_in_hours=Number(form.elements.hours.value);
      mutate(area,key,event.submitter,async()=>{
        await api('/admin/grants',{method:'POST',body});
        if (area.isConnected) feedback(key,'Доступ выдан.');
        await refresh();
      });
    };
    async function refresh() {
      const permissions=readArray(await api('/admin/grants'));
      if (!area.isConnected) return;
      list.replaceChildren();
      for (const item of permissions) {
        const expired=item.expires_at && new Date(item.expires_at).valueOf()<=Date.now();
        const status=item.revoked_at?'Отозван':expired?'Истёк':item.active===false?'Неактивен':'Активен';
        const {block,controls}=card(item.provider_name ?? 'Провайдер',status+' · '+(item.user_email ?? 'Пользователь')+' · '+(item.expires_at?'до '+fmt(item.expires_at):'без срока'));
        if (!item.revoked_at && !expired) {
          const revoke=action('Отозвать',()=>{
            if (!confirm('Отозвать доступ к этому провайдеру?')) return;
            mutate(area,key,revoke,async()=>{
              await api('/admin/grants/'+apiId(item.id),{method:'DELETE'});
              if (area.isConnected) feedback(key,'Доступ отозван.');
              await refresh();
            });
          });
          controls.append(revoke);
        }
        list.append(block);
      }
      if (!permissions.length) list.append(el('p','Общий доступ пока никому не выдан.','muted'));
    }
    await Promise.all([load(area,key,refresh),load(area,key,async()=>{
      const [providers,users]=await Promise.all([api('/providers'),api('/admin/users')]);
      if (!area.isConnected) return;
      const active=readArray(users).filter(user=>user.id!==userId && !user.blocked);
      const owned=readArray(providers).filter(provider=>!provider.shared && provider.kind!=='alibaba' && provider.shareable===true);
      for (const item of owned) form.elements.provider.add(new Option(item.name,item.id));
      for (const item of active) form.elements.user.add(new Option(item.email,item.id));
      if (!owned.length) form.elements.provider.add(new Option('Нет собственных провайдеров',''));
      if (!active.length) form.elements.user.add(new Option('Нет подходящих пользователей',''));
      form.querySelector('button').disabled=!(owned.length && active.length);
    })]);
  }

  async function update(area) {
    const {key,list}=pane(area,'Обновление GoLoom','Проверьте новую версию. Обновление запускает владелец, оно может ненадолго прервать работу сервиса.');
    const buttons=el('div',null,'admin-actions');
    const status=el('div',null,'admin-card update-card');
    const log=el('pre',null,'sandbox-output');
    log.setAttribute('aria-label','Журнал обновления');
    const read=action('Обновить статус',()=>refresh(true));
    const check=action('Проверить обновления',()=>post('check',check));
    const apply=action('Обновить сейчас',()=>{
      if (confirm('Запустить обновление GoLoom? Сервис может временно перестать отвечать.')) post('apply',apply);
    },'button primary');
    check.disabled=true; apply.disabled=true;
    buttons.append(read,check);
    if (owner) buttons.append(apply);
    list.append(status,buttons,log);
    let timer, until=0, busy=false;
    const schedule=()=>{
      clearTimeout(timer);
      if (area.isConnected && until>Date.now()) timer=setTimeout(()=>refresh(false),busy?5000:3000);
    };
    function render(data) {
      busy=busyState(data.state);
      const rows=el('dl');
      for (const [label,value] of [
        ['Статус',data.enabled?stateName(data.state):'Обновления не настроены'],
        ['Текущий коммит',data.current_commit||'Неизвестно'],
        ['Коммит в репозитории',data.remote_commit||'Ещё не проверен'],
        ['Доступно обновление',data.update_available?'Да':data.remote_commit?'Нет':'Ещё не проверено'],
        ['Проверено / изменено',fmt(data.updated_at)],
      ]) rows.append(el('dt',label),el('dd',value));
      status.replaceChildren(rows);
      log.textContent=data.log?String(data.log).slice(-16000):'Журнал пока пуст.';
      check.disabled=!data.enabled||busy;
      apply.disabled=!data.enabled||busy||!data.update_available;
      if (busy) {
        if (!until) until=Date.now()+22*60*1000;
        schedule();
      } else {
        clearTimeout(timer);
        until=0;
      }
    }
    async function refresh(manual) {
      if (!area.isConnected) {clearTimeout(timer); return;}
      if (manual) until=0;
      try {
        const data=await api('/admin/update');
        if (!area.isConnected) return;
        feedback(key);
        render(data);
      } catch (e) {
        if (!area.isConnected) return;
        feedback(key,busy || until>Date.now()?'Сервис перезапускается или временно недоступен. Продолжаем проверять статус.':errorText(e),true);
        schedule();
      }
    }
    function post(kind,button) {
      if (busy || (kind==='apply'&&!owner)) return;
      button.disabled=true;
      mutate(area,key,null,async()=>{
        try {
          const data=await api('/admin/update/'+kind,{method:'POST'});
          if (!area.isConnected) return;
          until=Date.now()+22*60*1000;
          render(data);
          feedback(key);
        } catch (e) {
          if (button.isConnected) button.disabled=false;
          throw e;
        }
      });
    }
    await refresh(true);
  }
}
