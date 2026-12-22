/*!
 * Copyright 2020 The Go Authors. All rights reserved.
 * Use of this source code is governed by a BSD-style
 * license that can be found in the LICENSE file.
 */
var s=document.querySelector(".js-fetchButton");s&&s.addEventListener("click",e=>{e.preventDefault(),m()});async function m(){var r;let e=document.querySelector(".js-fetchMessage"),n=document.querySelector(".js-fetchMessageSecondary"),t=document.querySelector(".js-fetchButton"),o=document.querySelector(".js-fetchLoading");if(!(e&&n&&t&&o))return;e.textContent=`Fetching ${e.dataset.path}`,n.textContent="Feel free to navigate away and check back later, we\u2019ll keep working on it!",t.style.display="none",o.style.display="block";let c=await fetch(`/fetch${window.location.pathname}`,{method:"POST"});if(c.ok){window.location.reload();return}let l=await c.text();o.style.display="none",n.textContent="";let a=new DOMParser,h=(r=a.parseFromString(l,"text/html").documentElement.textContent)!=null?r:"",d=a.parseFromString(h,"text/html").body;e.replaceChildren(...Array.from(d.childNodes,i))}function i(e){var n;if(e instanceof HTMLDivElement){let t=document.createElement("div");return t.className=e.className,t.append(...Array.from(e.childNodes,i)),t}if(e instanceof HTMLAnchorElement&&e.origin==="https://pkg.go.dev"){let t=document.createElement("a");return t.href=e.href,t.textContent=e.textContent,t}return(n=e.textContent)!=null?n:""}
/*!
 * @license
 * Copyright 2020 The Go Authors. All rights reserved.
 * Use of this source code is governed by a BSD-style
 * license that can be found in the LICENSE file.
 */
//# sourceMappingURL=fetch.js.map
