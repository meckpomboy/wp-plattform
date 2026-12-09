/* FAQ-Bot: answers prepared questions in the browser. No AI, no requests, nothing is stored. */
(function (root) {
	'use strict';

	var STOP = ('der die das den dem des ein eine einen einem einer eines und oder aber ich wir sie ihr ihre ihren ' +
		'ist sind war wird kann koennen muss wie was wer wo wann warum wieso welche welcher welches fuer mit von bei ' +
		'nach zum zur ueber auf aus als auch nicht noch nur mein meine meinen habe haben hat hab gibt gibts es im in ' +
		'am an zu so da dann wenn man mir mich dich dir uns euch bitte mal').split(' ');

	function normalize(text) {
		return String(text).toLowerCase()
			.replace(/\u00e4/g, 'ae').replace(/\u00f6/g, 'oe').replace(/\u00fc/g, 'ue').replace(/\u00df/g, 'ss')
			.normalize('NFD').replace(/[\u0300-\u036f]/g, '');
	}

	function tokens(text) {
		return normalize(text).split(/[^a-z0-9]+/).filter(function (t) {
			return t.length >= 3 && STOP.indexOf(t) === -1;
		});
	}

	// Equal, one starts with the other, or a long common start (Lieferung, liefern).
	function similar(a, b) {
		if (a === b) { return true; }
		var min = Math.min(a.length, b.length);
		if (min >= 4 && (a.indexOf(b) === 0 || b.indexOf(a) === 0)) { return true; }
		var i = 0;
		while (i < min && a.charAt(i) === b.charAt(i)) { i++; }
		return i >= 4 && i >= min - 2;
	}

	function prepare(items) {
		return items.map(function (item) {
			return { item: item, q: tokens(item.q), k: tokens(item.k) };
		});
	}

	function score(entry, input) {
		var total = 0;
		input.forEach(function (t) {
			var best = 0;
			entry.k.forEach(function (x) { if (best < 3 && similar(t, x)) { best = 3; } });
			entry.q.forEach(function (x) { if (best < 2 && similar(t, x)) { best = 2; } });
			total += best;
		});
		return total;
	}

	// Returns {kind: 'answer', item} | {kind: 'suggest', items} | {kind: 'none'}.
	function match(prepared, text) {
		var input = tokens(text);
		if (!input.length) { return { kind: 'none' }; }
		var scored = prepared.map(function (e) { return { item: e.item, score: score(e, input) }; })
			.filter(function (s) { return s.score > 0; })
			.sort(function (a, b) { return b.score - a.score; });
		if (!scored.length) { return { kind: 'none' }; }
		var best = scored[0].score, second = scored.length > 1 ? scored[1].score : 0;
		if (best >= 3 && best >= second * 1.5) { return { kind: 'answer', item: scored[0].item }; }
		return { kind: 'suggest', items: scored.slice(0, 3).map(function (s) { return s.item; }) };
	}

	function readable(hex) {
		var m = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(hex || '');
		if (!m) { return '#ffffff'; }
		var l = [1, 2, 3].map(function (i) {
			var c = parseInt(m[i], 16) / 255;
			return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
		});
		return 0.2126 * l[0] + 0.7152 * l[1] + 0.0722 * l[2] > 0.4 ? '#111111' : '#ffffff';
	}

	var api = { normalize: normalize, tokens: tokens, prepare: prepare, match: match, readable: readable };
	if (typeof module !== 'undefined' && module.exports) { module.exports = api; }
	if (typeof document === 'undefined') { return; }

	function el(tag, cls, text) {
		var e = document.createElement(tag);
		if (cls) { e.className = cls; }
		if (text !== undefined) { e.textContent = text; }
		return e;
	}

	var SVG = 'http://www.w3.org/2000/svg';
	function svg(tag, attrs) {
		var e = document.createElementNS(SVG, tag);
		Object.keys(attrs).forEach(function (k) { e.setAttribute(k, attrs[k]); });
		return e;
	}

	// A round picture: the image of the owner, or a small friendly face.
	function avatar(url) {
		var a = el('span', 'wppfaq-avatar');
		a.setAttribute('aria-hidden', 'true');
		if (/^https?:\/\//i.test(url || '')) {
			var img = el('img');
			img.src = url; img.alt = ''; img.loading = 'lazy';
			a.appendChild(img);
			return a;
		}
		var s = svg('svg', { viewBox: '0 0 40 40', focusable: 'false' });
		s.appendChild(svg('line', { x1: 20, y1: 5, x2: 20, y2: 10, stroke: 'currentColor', 'stroke-width': 2.5, 'stroke-linecap': 'round' }));
		s.appendChild(svg('circle', { cx: 20, cy: 5, r: 2.4, fill: 'currentColor' }));
		s.appendChild(svg('rect', { x: 7, y: 10, width: 26, height: 22, rx: 9, fill: 'currentColor' }));
		s.appendChild(svg('circle', { cx: 15, cy: 20, r: 2.6, fill: '#fff' }));
		s.appendChild(svg('circle', { cx: 25, cy: 20, r: 2.6, fill: '#fff' }));
		s.appendChild(svg('path', { d: 'M14.5 26 Q20 30.5 25.5 26', stroke: '#fff', 'stroke-width': 2.2, fill: 'none', 'stroke-linecap': 'round' }));
		a.appendChild(s);
		return a;
	}

	// Text with line breaks; web addresses become links. Built with the DOM, never as HTML.
	function richText(text) {
		var box = el('div');
		String(text).split(/\r?\n/).forEach(function (line) {
			if (!line.trim()) { return; }
			var p = el('p');
			line.split(/(https?:\/\/[^\s<>"']+)/g).forEach(function (part, i) {
				if (i % 2 === 0) { p.appendChild(document.createTextNode(part)); return; }
				var url = part.replace(/[.,;:!?)]+$/, '');
				var a = el('a', '', url);
				a.href = url; a.target = '_blank'; a.rel = 'noopener noreferrer';
				p.appendChild(a);
				p.appendChild(document.createTextNode(part.slice(url.length)));
			});
			box.appendChild(p);
		});
		return box;
	}

	function init() {
		var node = document.getElementById('wppfaq-data');
		if (!node) { return; }
		var data;
		try { data = JSON.parse(node.textContent); } catch (e) { return; }
		var o = data.options || {}, items = data.items || [];
		if (!items.length) { return; }
		var prepared = prepare(items);
		var name = o.name || 'Assistent';
		var calm = !!(root.matchMedia && root.matchMedia('(prefers-reduced-motion: reduce)').matches);

		var host = el('div', 'wppfaq');
		host.style.setProperty('--wppfaq-accent', /^#[0-9a-f]{6}$/i.test(o.color) ? o.color : '#1d4ed8');
		host.style.setProperty('--wppfaq-on-accent', readable(o.color));

		var toggle = el('button', 'wppfaq-toggle');
		toggle.type = 'button';
		toggle.setAttribute('aria-expanded', 'false');
		toggle.setAttribute('aria-controls', 'wppfaq-panel');
		toggle.appendChild(avatar(o.avatar));
		toggle.appendChild(el('span', 'wppfaq-toggle-text', o.label || 'Fragen?'));
		toggle.appendChild(el('span', 'wppfaq-dot'));

		var teaser = null;
		if (o.teaser) {
			teaser = el('div', 'wppfaq-teaser');
			teaser.setAttribute('aria-hidden', 'true');
			teaser.appendChild(el('strong', '', name));
			teaser.appendChild(el('span', '', o.teaser));
			teaser.hidden = true;
		}

		var panel = el('section', 'wppfaq-panel');
		panel.id = 'wppfaq-panel';
		panel.hidden = true;
		panel.setAttribute('role', 'dialog');
		panel.setAttribute('aria-label', name + ': ' + (o.title || 'Häufige Fragen'));

		var head = el('div', 'wppfaq-head');
		head.appendChild(avatar(o.avatar));
		var who = el('div', 'wppfaq-who');
		who.appendChild(el('h2', '', name));
		who.appendChild(el('span', '', o.title || 'Häufige Fragen'));
		head.appendChild(who);
		var close = el('button', 'wppfaq-close', '×');
		close.type = 'button';
		close.setAttribute('aria-label', 'Schließen');
		head.appendChild(close);

		var log = el('div', 'wppfaq-log');
		log.setAttribute('role', 'log');
		log.setAttribute('aria-live', 'polite');

		var chips = el('div', 'wppfaq-chips');
		var form = el('form', 'wppfaq-form');
		var input = el('input');
		input.type = 'text';
		input.maxLength = 120;
		input.placeholder = 'Stichwort eingeben';
		input.setAttribute('aria-label', 'Ihre Frage');
		input.autocomplete = 'off';
		var send = el('button', '', 'Fragen');
		send.type = 'submit';
		form.appendChild(input);
		form.appendChild(send);

		panel.appendChild(head);
		panel.appendChild(log);
		panel.appendChild(chips);
		panel.appendChild(form);
		if (teaser) { host.appendChild(teaser); }
		host.appendChild(panel);
		host.appendChild(toggle);

		function bottom() { log.scrollTop = log.scrollHeight; }

		function row(kind) {
			var r = el('div', 'wppfaq-row wppfaq-row-' + kind);
			if (kind === 'bot') { r.appendChild(avatar(o.avatar)); }
			var b = el('div', 'wppfaq-msg wppfaq-' + kind);
			r.appendChild(b);
			log.appendChild(r);
			bottom();
			return b;
		}

		// The answer comes after a short pause with three dots, unless motion is unwanted.
		function reply(fill) {
			if (calm) { fill(row('bot')); bottom(); return; }
			var typing = row('bot');
			typing.classList.add('wppfaq-typing');
			typing.parentNode.setAttribute('aria-hidden', 'true');
			for (var i = 0; i < 3; i++) { typing.appendChild(el('i')); }
			setTimeout(function () {
				typing.parentNode.parentNode.removeChild(typing.parentNode);
				fill(row('bot'));
				bottom();
			}, 450);
		}

		function ask(item) {
			row('user').textContent = item.q;
			reply(function (b) { b.appendChild(richText(item.a)); });
		}

		function chip(item, into) {
			var c = el('button', 'wppfaq-chip', item.q);
			c.type = 'button';
			c.addEventListener('click', function () { ask(item); });
			into.appendChild(c);
		}

		function contact(b) {
			b.appendChild(el('p', '', o.contact || 'Bitte wenden Sie sich an unseren Kundendienst.'));
			var links = el('p', 'wppfaq-links');
			function add(href, text) {
				var a = el('a', '', text);
				a.href = href;
				links.appendChild(a);
			}
			if (o.phone) { add('tel:' + String(o.phone).replace(/[^0-9+]/g, ''), o.phone); }
			if (o.email) { add('mailto:' + o.email, o.email); }
			if (/^https?:\/\//i.test(o.url || '')) { add(o.url, 'Kontaktseite'); }
			if (links.childNodes.length) { b.appendChild(links); }
		}

		row('bot').appendChild(el('p', '', o.greeting || 'Wählen Sie eine Frage.'));
		chips.appendChild(el('div', 'wppfaq-chips-title', 'Häufige Fragen'));
		items.forEach(function (item) { chip(item, chips); });

		form.addEventListener('submit', function (e) {
			e.preventDefault();
			var text = input.value.trim();
			if (!text) { return; }
			row('user').textContent = text;
			input.value = '';
			var r = match(prepared, text);
			reply(function (b) {
				if (r.kind === 'answer') {
					b.appendChild(richText(r.item.a));
				} else if (r.kind === 'suggest') {
					b.appendChild(el('p', '', 'Meinen Sie eine dieser Fragen?'));
					var box = el('div', 'wppfaq-suggest');
					r.items.forEach(function (item) { chip(item, box); });
					b.appendChild(box);
				} else {
					contact(b);
				}
			});
		});

		var hideTeaser = function () { if (teaser) { teaser.hidden = true; } };
		function setOpen(open) {
			panel.hidden = !open;
			toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
			host.classList.toggle('wppfaq-open', open);
			if (open) { hideTeaser(); input.focus(); } else { toggle.focus(); }
		}
		toggle.addEventListener('click', function () { setOpen(panel.hidden); });
		close.addEventListener('click', function () { setOpen(false); });
		panel.addEventListener('keydown', function (e) { if (e.key === 'Escape') { setOpen(false); } });
		if (teaser) {
			teaser.addEventListener('click', function () { setOpen(true); });
			// Once per page view, never while the panel is open.
			setTimeout(function () { if (panel.hidden) { teaser.hidden = false; setTimeout(hideTeaser, 12000); } }, 3500);
		}

		document.body.appendChild(host);
	}

	if (document.readyState === 'loading') { document.addEventListener('DOMContentLoaded', init); } else { init(); }
})(this);
