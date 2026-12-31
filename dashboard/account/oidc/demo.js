'use strict';

// Scenarios are local UI fixtures. Only the server may authorize a real session.
const byId = id => document.getElementById(id);
const scenario = byId('scenario');
const managed = byId('managed');
const local = byId('local');
const end = byId('end');
const title = byId('title');
const notice = byId('notice');

function render(message = '', signedIn = false) {
  title.textContent = signedIn ? 'Signed in as a viewer' : 'Sign in to FlowWatch';
  end.hidden = !signedIn;
  scenario.disabled = signedIn;
  local.hidden = byId('help').hidden = signedIn;
  managed.hidden = signedIn || scenario.value === 'off';
  local.classList.toggle('fw-button--primary', managed.hidden);
  notice.hidden = !message;
  notice.textContent = message;
  notice.classList.toggle('fw-warn', !signedIn);
  notice.classList.toggle('fw-good', signedIn);
}

scenario.value = 'off';
scenario.addEventListener('change', () => render());
managed.addEventListener('click', () => {
  if (scenario.value === 'viewer') {
    render('You can view traffic summaries. Signing out here ends only your FlowWatch session.', true);
    title.focus();
  } else {
    render(scenario.value === 'outage'
      ? 'Organization sign-in is unavailable. Try again later or use a local account.'
      : 'This account has no access. Ask your operator for access or use a local account.');
    notice.focus();
  }
});
end.addEventListener('click', () => {
  render();
  managed.focus();
});
render();
