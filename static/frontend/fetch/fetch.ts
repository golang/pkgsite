/*!
 * @license
 * Copyright 2020 The Go Authors. All rights reserved.
 * Use of this source code is governed by a BSD-style
 * license that can be found in the LICENSE file.
 */

const fetchButton = document.querySelector('.js-fetchButton');
if (fetchButton) {
  fetchButton.addEventListener('click', e => {
    e.preventDefault();
    fetchPath();
  });
}

async function fetchPath() {
  const fetchMessageEl = document.querySelector<HTMLHeadingElement>('.js-fetchMessage');
  const fetchMessageSecondary = document.querySelector<HTMLParagraphElement>(
    '.js-fetchMessageSecondary',
  );
  const fetchButton = document.querySelector<HTMLButtonElement>('.js-fetchButton');
  const fetchLoading = document.querySelector<HTMLDivElement>('.js-fetchLoading');
  if (!(fetchMessageEl && fetchMessageSecondary && fetchButton && fetchLoading)) {
    return;
  }
  fetchMessageEl.textContent = `Fetching ${fetchMessageEl.dataset.path}`;
  fetchMessageSecondary.textContent =
    'Feel free to navigate away and check back later, we’ll keep working on it!';
  fetchButton.style.display = 'none';
  fetchLoading.style.display = 'block';

  const response = await fetch(`/fetch${window.location.pathname}`, { method: 'POST' });
  if (response.ok) {
    window.location.reload();
    return;
  }
  const responseText = await response.text();
  fetchLoading.style.display = 'none';
  fetchMessageSecondary.textContent = '';
  // The response is escaped HTML: parse it once to unescape it, and again to
  // get its elements.
  const parser = new DOMParser();
  const html = parser.parseFromString(responseText, 'text/html').documentElement.textContent ?? '';
  const message = parser.parseFromString(html, 'text/html').body;
  fetchMessageEl.replaceChildren(...Array.from(message.childNodes, sanitize));
}

// sanitize copies a div or a pkg.go.dev link, and reduces any other node to
// its text.
function sanitize(node: Node): Node | string {
  if (node instanceof HTMLDivElement) {
    const div = document.createElement('div');
    div.className = node.className;
    div.append(...Array.from(node.childNodes, sanitize));
    return div;
  }
  if (node instanceof HTMLAnchorElement && node.origin === 'https://pkg.go.dev') {
    const a = document.createElement('a');
    a.href = node.href;
    a.textContent = node.textContent;
    return a;
  }
  return node.textContent ?? '';
}

export {};
