// Offline fixture only. This is neither a credential store nor an authorization
// boundary. A live adapter must use the cookie-backed service in api/auth.
function syntheticSession(now = Date.now) {
  const minute = 60000;
  let next = 4, session = null;
  const attempts = new Map();
  const accounts = [
    { id:'1', name:'alex', role:'admin', disabled:false },
    { id:'2', name:'sam', role:'viewer', disabled:false },
    { id:'3', name:'jules', role:'viewer', disabled:true }
  ];
  const passwords = new Map(accounts.map(a => [a.id, 'synthetic-demo-only']));
  function fail(status, error, retryAfter) {
    throw Object.assign(new Error(error), { status, error, retryAfter });
  }
  const account = id => accounts.find(a => a.id === id);
  function current() {
    if (!session || now() >= Math.min(session.idle, session.end)) {
      session = null;
      fail(401, 'sign_in_required');
    }
    return account(session.id);
  }
  function manage() {
    if (current().role !== 'admin') fail(403, 'forbidden');
  }
  function view() {
    const { name, role } = current();
    return { name, role, permissions:role === 'admin' ? ['manage_accounts','read_summary'] : ['read_summary'],
      idle_ends_utc:new Date(session.idle).toISOString(), ends_utc:new Date(session.end).toISOString() };
  }
  function start(user) {
    session = { id:user.id, idle:now()+30*minute, end:now()+720*minute };
    return view();
  }
  function verify(name, user, password, login) {
    const attempt = attempts.get(name) || { count:0, until:0 };
    if (attempt.until > now()) fail(429, 'too_many_attempts', Math.ceil((attempt.until-now())/1000));
    if (!user || user.disabled || passwords.get(user.id) !== password) {
      if (++attempt.count >= 5) attempt.until = now()+minute*Math.min(15, 2**(attempt.count-5));
      attempts.set(name, attempt);
      fail(login ? 401 : 403, login ? 'sign_in_failed' : 'wrong_password');
    }
    attempts.delete(name);
  }
  function checkPassword(value) {
    const length = [...value].length;
    if (length < 15 || length > 128) fail(400, 'password_length');
  }
  function change(id, patch) {
    const user = account(id);
    if (!user) fail(404, 'not_found');
    if (patch && !['viewer','admin'].includes(patch.role)) fail(400, 'invalid_role');
    if ((!patch || patch.disabled || patch.role !== 'admin') &&
        !accounts.some(a => a !== user && a.role === 'admin' && !a.disabled)) fail(409, 'last_admin');
    if (patch) {
      if (patch.role === user.role && patch.disabled === user.disabled) return;
      user.role = patch.role;
      user.disabled = patch.disabled;
    } else {
      accounts.splice(accounts.indexOf(user), 1);
      passwords.delete(id);
    }
    if (session?.id === id) session = null;
  }
  return {
    login({name,password}) {
      name = name.trim().toLowerCase();
      const user = accounts.find(a => a.name === name);
      verify(name, user, password, true);
      return start(user);
    },
    session:view,
    logout() { session = null; },
    activity() { current(); session.idle = now()+30*minute; return view(); },
    password({current:old, new:value}) {
      const user = current();
      verify(user.name, user, old, false);
      checkPassword(value);
      passwords.set(user.id, value);
      return start(user);
    },
    list() { manage(); return { accounts:accounts.map(a => ({...a})) }; },
    create({name,password,role}) {
      manage();
      name = name.trim().toLowerCase();
      if (!/^[a-z0-9][a-z0-9._@-]{0,63}$/.test(name)) fail(400, 'invalid_name');
      if (!['admin','viewer'].includes(role)) fail(400, 'invalid_role');
      if (accounts.some(a => a.name === name)) fail(409, 'name_taken');
      checkPassword(password);
      const user = {id:String(next++), name, role, disabled:false};
      accounts.push(user);
      passwords.set(user.id, password);
    },
    update(id, patch) { manage(); change(id, patch); },
    remove(id) { manage(); change(id, null); },
    // Test seam for another administrator invalidating this session.
    externalChange:change
  };
}
if (typeof module !== 'undefined') module.exports = syntheticSession;
