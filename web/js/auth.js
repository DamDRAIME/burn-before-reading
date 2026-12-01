// The session lives in the HttpOnly `__Host-bbr_session` cookie set by the server on
// /users/claim and /users/join: page scripts can't read it, and the browser sends it on
// every same-origin request. Whether this device is signed in is learned from /user/me.

function read(key) {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function write(key, value) {
  try {
    if (value) localStorage.setItem(key, value);
    else localStorage.removeItem(key);
  } catch {
    // Storage blocked (private mode, site data disabled): preferences last until reload.
  }
}

// Tokens kept here before the session cookie: they are never sent any more, so forget them.
write('bbr.adminToken', null);
write('bbr.userToken', null);

export function readPref(key) {
  return read(`bbr.pref.${key}`);
}

export function writePref(key, value) {
  write(`bbr.pref.${key}`, value);
}
