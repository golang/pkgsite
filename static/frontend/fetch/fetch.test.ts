/**
 * @license
 * Copyright 2026 The Go Authors. All rights reserved.
 * Use of this source code is governed by a BSD-style
 * license that can be found in the LICENSE file.
 */

describe('fetch', () => {
  let message: HTMLElement;

  const escape = (html: string) => {
    const el = document.createElement('div');
    el.textContent = html;
    return el.innerHTML;
  };

  // request clicks the Request button and waits for the failed response body
  // to be displayed.
  const request = async (body: string) => {
    window.fetch = jest.fn().mockResolvedValue({ ok: false, text: () => Promise.resolve(body) });
    document.querySelector<HTMLButtonElement>('.js-fetchButton')?.click();
    await new Promise(resolve => setTimeout(resolve));
  };

  beforeEach(async () => {
    document.body.innerHTML = `
      <h3 class="js-fetchMessage" data-path="example.com/m/p"></h3>
      <div class="js-fetchLoading"></div>
      <p class="js-fetchMessageSecondary"></p>
      <button class="js-fetchButton"></button>`;
    message = document.querySelector('.js-fetchMessage') as HTMLElement;
    await jest.isolateModulesAsync(async () => {
      await import('./fetch');
    });
  });

  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('shows a plain text message', async () => {
    await request('"example.com/m/p" could not be found.\n');
    expect(message.innerHTML.trim()).toBe('"example.com/m/p" could not be found.');
  });

  it('shows a message with a link', async () => {
    const html =
      '<div class="Error-message">example.com/m/p could not be found.</div>' +
      '<div class="Error-message">However, you can view ' +
      '<a href="https://pkg.go.dev/example.com/m">module example.com/m</a>.</div>';
    await request(escape(html));
    expect(message.innerHTML).toBe(html);
  });

  it('does not inject other markup', async () => {
    await request(
      escape(
        '<div class="c" onclick="alert(1)">a<img src="x" onerror="alert(1)"></div>' +
          '<a href="javascript:alert(1)">b</a><a href="https://example.com/">c</a>' +
          '<p><b onclick="alert(1)">d</b></p><svg><a href="https://pkg.go.dev/">e</a></svg>',
      ),
    );
    expect(message.innerHTML.trim()).toBe('<div class="c">a</div>bcde');
  });
});
