const HTTP = {
  400:'Проверьте введённые данные.', 401:'Войдите снова, чтобы продолжить.',
  403:'У вас нет доступа к этому действию.', 404:'Запись не найдена или больше недоступна.',
  409:'Действие конфликтует с текущим состоянием. Обновите список и попробуйте снова.',
  413:'Слишком большой объём данных.', 415:'Неподдерживаемый формат данных.',
  422:'Не удалось обработать эти данные.', 429:'Слишком много запросов. Попробуйте чуть позже.',
  502:'Внешний сервис не ответил. Попробуйте позже.',
  503:'Сервис временно недоступен. Попробуйте позже.',
};
const TEXT = {
  'API key is required':'Введите API-ключ.',
  'Invalid API key':'Не удалось принять API-ключ. Проверьте его формат.',
  'Invalid provider name or model':'Проверьте название провайдера и идентификатор модели.',
  'Invalid message, provider, or model':'Проверьте сообщение, провайдера и идентификатор модели.',
  'Provider endpoint is no longer approved':'Этот адрес провайдера больше не разрешён. Выберите другой.',
  'Custom provider must use an administrator-approved HTTPS origin and a clean base path':'Для своего провайдера укажите разрешённый администратором HTTPS-адрес API без параметров.',
  'Supply a new key when changing endpoint':'При смене адреса провайдера нужно ввести новый ключ.',
  'Provider not found':'Провайдер или доступ к нему больше недоступны. Выберите другого.',
  'Provider limit reached':'Достигнут лимит провайдеров.',
  'Incorrect email or password':'Неверная почта или пароль.',
  'Use a valid email address and a password of 12 to 72 bytes':'Укажите действительную почту и пароль длиной от 12 до 72 байт.',
  'Registration is disabled':'Открытая регистрация отключена. Нужен действующий код приглашения.',
  'Registration is disabled or invite is invalid':'Регистрация без приглашения недоступна или срок приглашения истёк.',
  "Invalid, expired, or used invitation":"Код приглашения неверный, уже использован или его срок истёк.",
  "Expiration must be 1–720 hours":"Выберите срок от 1 до 720 часов.",
  "Active invitation limit reached":"Достигнут лимит активных приглашений.",
  "Grant already active or grant limit reached":"Доступ уже выдан или достигнут лимит общих провайдеров.",
  'Could not register with that email':'Не удалось зарегистрировать этот адрес. Проверьте почту или войдите в существующий аккаунт.',
  'Too many authentication attempts':'Слишком много попыток входа. Попробуйте чуть позже.',
  'Chat has a request in progress':'В этом чате уже обрабатывается запрос. Дождитесь его завершения.',
  'Chat limit reached':'Достигнут лимит чатов.', 'Chat not found':'Чат не найден.',
  'Instructions are too long':'Инструкции слишком длинные.',
  'Memory must be 1–2000 bytes':'Факт должен занимать от 1 до 2 000 байт.',
  'Memory not found':'Факт не найден.', 'Memory limit reached':'Достигнут лимит сохранённых фактов.',
  'Invalid file name':'Недопустимое имя файла.',
  'File not found':'Файл не найден.', 'File already exists':'Файл с таким именем уже есть. Отметьте «Заменить файл с таким же именем», если хотите заменить его.',
  'File or workspace size limit reached':'Превышен допустимый размер файла или рабочей папки.',
  'Workspace limit reached':'Достигнут лимит файлов или объёма рабочей папки.',
  'Invalid sandbox tool or script':'Проверьте язык и текст запускаемого кода.',
  'Sandbox is not configured':'Администратор не настроил песочницу.',
  'Sandbox is busy or unavailable':'Песочница занята или недоступна.',
  'Sandbox could not run script':'Песочница не смогла выполнить код.',
  'GitHub integration is disabled':'Интеграция с GitHub на сервере отключена.',
  'Invalid Git author information':'Проверьте имя и почту автора Git.',
  'Invalid GitHub access token':'Проверьте формат токена GitHub.',
  'Choose an allowlisted GitHub repository and a simple existing branch name':'Выберите разрешённый репозиторий и укажите имя существующей ветки.',
  'Use a new chat for another GitHub snapshot':'Для другого снимка репозитория создайте новый чат.',
  'Use an empty chat workspace for GitHub import':'Для импорта из GitHub используйте чат без файлов.',
  'No eligible top-level regular files found':'В корне репозитория нет файлов, подходящих для импорта.',
  'No enabled GitHub workspace snapshot':'В чате нет активного снимка репозитория.',
  'Review the exact workspace changes, provide a one-line message, and confirm the commit':'Проверьте изменения, укажите однострочное сообщение и подтвердите отправку коммита.',
  'Text diff unavailable for this file':'Текстовое сравнение для этого файла недоступно.',
  'Workspace changed; review a new Git preview':'Файлы изменились. Обновите предпросмотр перед отправкой.',
  'Configure a GitHub access token to commit':'Перед отправкой коммита укажите токен GitHub в настройках.',
  'No diff for this file':'Для этого файла нет изменений.',
};

const PROVIDER = {
  400:'Провайдер не принял запрос. Проверьте идентификатор модели и базовый URL API.',
  401:'Провайдер отклонил API-ключ. Проверьте ключ и при необходимости замените его в настройках.',
  402:'На стороне провайдера закончились средства или недоступен выбранный тариф.',
  403:'Ключ не даёт доступа к выбранной модели. Проверьте модель и разрешения ключа.',
  404:'Провайдер не нашёл модель или адрес API. Проверьте идентификатор модели и базовый URL.',
  408:'Провайдер не ответил вовремя. Повторите запрос позже.',
  422:'Модель не приняла параметры запроса. Проверьте совместимость модели с потоковыми ответами и инструментами.',
  429:'Провайдер ограничил частоту запросов или исчерпал квоту. Проверьте лимиты и попробуйте позже.',
};
const PROVIDER_TEXT = {
  'Could not connect to model provider':'Не удалось подключиться к провайдеру. Проверьте адрес API или повторите запрос позже.',
  'Provider did not return an SSE stream':'Провайдер не вернул потоковый ответ. Проверьте, поддерживает ли модель потоковую выдачу.',
  'Provider returned an empty reply':'Модель вернула пустой ответ. Повторите запрос или выберите другую модель.',
  'Provider stream was interrupted':'Связь с провайдером прервалась. Попробуйте снова.',
  'Provider did not complete the response':'Провайдер не закончил ответ. Попробуйте снова.',
  'Response too long':'Ответ модели превышает допустимый размер.',
  'Tool-call limit reached':'Модель достигла лимита вызовов инструментов. Попробуйте разбить задачу на части.',
  'Could not save model response':'Ответ модели получен, но GoLoom не смог его сохранить.',
};
export function providerError(payload) {
  const raw = typeof payload?.error === 'string' ? payload.error : '';
  const status = Number(payload?.provider_status ?? raw.match(/^Model provider returned HTTP (\d{3})$/)?.[1]);
  if (PROVIDER[status]) return PROVIDER[status];
  if (status >= 500) return 'У провайдера временный сбой. Повторите запрос позже или выберите другую модель.';
  return (Object.hasOwn(PROVIDER_TEXT,raw)?PROVIDER_TEXT[raw]:undefined) ?? (Object.hasOwn(TEXT,raw)?TEXT[raw]:undefined) ?? 'Не удалось получить ответ от модели. Проверьте провайдера и попробуйте снова.';
}
const CODES = {
  invalid_provider_url:'Укажите HTTPS-адрес API без отдельного порта, логина, пароля и параметров.',
  provider_host_not_allowed:'Провайдер расположен на неразрешённом домене. Обратитесь к администратору GoLoom или выберите другой адрес.',
  invalid_provider_api_key:'API-ключ содержит недопустимые символы или превышает ограничение длины.',
  invalid_provider_kind:'Выберите поддерживаемый тип провайдера.',
  provider_api_key_required:'Введите API-ключ для выбранного провайдера.',
};
export function errorText(error,fallback='Не удалось выполнить действие. Попробуйте ещё раз.') {
  if (Object.hasOwn(CODES,error?.code)) return CODES[error.code];
  const raw = typeof error?.message === 'string' ? error.message : '';
  if (error?.code==='provider_host_not_allowed') {
    if (raw.includes('CUSTOM_PROVIDER_HOSTS')) return 'Домен не разрешён. Добавьте его в CUSTOM_PROVIDER_HOSTS или попросите администратора разрешить публичные HTTPS-адреса.';
    if (raw.includes('public DNS hostname')) return 'Укажите публичное DNS-имя: IP-адреса и локальные имена недоступны.';
  }
  if (error?.code==='provider_api_key_required' && raw.includes('changing provider')) return 'При смене типа провайдера или адреса введите API-ключ заново.';

  if (Object.hasOwn(TEXT,raw)) return TEXT[raw];
  if (error?.status) return HTTP[error.status] ?? fallback;
  if (error?.name === 'TypeError') return 'Не удалось связаться с GoLoom. Проверьте подключение и попробуйте снова.';
  if (/^[А-Яа-яЁё]/.test(raw)) return raw;
  return fallback;
}
