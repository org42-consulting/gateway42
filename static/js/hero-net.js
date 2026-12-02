/* Copied unchanged from the org42.net repo (assets/js/hero-net.js): keep the two in sync. */
/* ============================================================
   Org42. — hero-net.js
   Subtle animated 3D network behind the hero (canvas, no deps).
   - Perspective point cloud, slow orbit, mouse parallax
   - Synapses: glowing pulses travel along connections, flash the
     target node and may chain-fire onwards
   - Pauses when off-screen / tab hidden
   - prefers-reduced-motion: much slower drift, no synapses, no parallax
   ============================================================ */
(function () {
  'use strict';

  var cv = document.getElementById('heroNet');
  if (!cv) return;
  var hero = cv.parentElement;
  var ctx = cv.getContext('2d');
  if (!ctx) return;

  var BOX = 300, LINK = 130, FOV = 520, CAMZ = 620;
  var COLOR = '150,162,170';
  // Synapse tuning
  var SYN = { rate: 2.5, speed: 260, chain: 0.55, trail: 90, glow: 11, bright: 1, flash: 0.5 };
  var SYN_COLOR = { light: '30,140,165', dark: '93,206,199' }; // teal
  var reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  var synapses = cv.dataset.synapses !== 'off'; // data-synapses="off" disables the shooting pulses
  var SPEED = reduced ? 0.3 : 1.3;

  var W, H, pts = [], proj = [], adj = [], syn = [];
  var t = 0, last = performance.now(), nextFire = 0;
  var visible = true, running = false;
  var mx = 0, my = 0, tmx = 0, tmy = 0;

  // Seeded RNG: stable layout between loads
  var seed = 7;
  function rnd() { seed = (seed * 16807) % 2147483647; return (seed - 1) / 2147483646; }

  function build() {
    var dpr = Math.min(window.devicePixelRatio || 1, 2);
    W = hero.clientWidth;
    H = hero.clientHeight;
    cv.width = W * dpr;
    cv.height = H * dpr;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    pts = [];
    syn = [];
    seed = 7;
    var n = Math.round(Math.min(46, Math.max(22, W / 24)));
    for (var i = 0; i < n; i++) {
      pts.push({
        x: (rnd() * 2 - 1) * BOX, y: (rnd() * 2 - 1) * BOX * 0.7, z: (rnd() * 2 - 1) * BOX,
        vx: (rnd() - 0.5) * 34, vy: (rnd() - 0.5) * 34, vz: (rnd() - 0.5) * 34,
        r: 4 + rnd() * 5, flash: 0
      });
    }
    draw(0);
  }

  function draw(dt) {
    t += dt;
    mx += (tmx - mx) * 0.04;
    my += (tmy - my) * 0.04;
    ctx.clearRect(0, 0, W, H);

    var ang = t * 0.16 + mx * 0.8, ca = Math.cos(ang), sa = Math.sin(ang);
    var tilt = -0.25 + my * 0.4, ct = Math.cos(tilt), st = Math.sin(tilt);
    var sc = Math.min(1.6, Math.max(0.9, W * 0.0012));
    var hw = BOX * (FOV / CAMZ) * sc;      // approx. half-width of the cloud
    var cx = W - hw * 0.45, cy = H * 0.72; // lean against the right edge, nodes bleed off-screen
    var i, j, p, a, b;

    for (i = 0; i < pts.length; i++) {
      p = pts[i];
      p.x += p.vx * dt; p.y += p.vy * dt; p.z += p.vz * dt;
      if (p.x > BOX || p.x < -BOX) p.vx = -p.vx;
      if (p.y > BOX * 0.7 || p.y < -BOX * 0.7) p.vy = -p.vy;
      if (p.z > BOX || p.z < -BOX) p.vz = -p.vz;
      if (p.flash > 0) p.flash = Math.max(0, p.flash - dt * 1.6);
      var x1 = p.x * ca + p.z * sa, z1 = -p.x * sa + p.z * ca;
      var y2 = p.y * ct - z1 * st, z2 = p.y * st + z1 * ct;
      var f = FOV / (CAMZ + z2);
      proj[i] = {
        sx: cx + x1 * f * sc, sy: cy + y2 * f * sc, f: f,
        depth: Math.min(1, Math.max(0, (z2 + BOX) / (2 * BOX))),
        x: x1, y: y2, z: z2, p: p
      };
      adj[i] = [];
    }

    // Edges
    var maxD = LINK * 1.9;
    for (i = 0; i < proj.length; i++) {
      for (j = i + 1; j < proj.length; j++) {
        a = proj[i]; b = proj[j];
        var dx = a.x - b.x, dy = a.y - b.y, dz = a.z - b.z;
        var d3 = Math.sqrt(dx * dx + dy * dy + dz * dz);
        if (d3 < maxD) {
          adj[i].push(j); adj[j].push(i);
          var k = 1 - d3 / maxD;
          var dep = 1 - (a.depth + b.depth) / 2 * 0.55;
          ctx.strokeStyle = 'rgba(' + COLOR + ',' + Math.min(1, k * 1.1 * dep).toFixed(3) + ')';
          ctx.lineWidth = (0.8 + k * 2.4) * ((a.f + b.f) / 2) * 1.1;
          ctx.beginPath(); ctx.moveTo(a.sx, a.sy); ctx.lineTo(b.sx, b.sy); ctx.stroke();
        }
      }
    }

    var col = SYN_COLOR[document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light'];

    // Spontaneous synapse firing
    if (synapses && !reduced && dt > 0 && t > nextFire) {
      for (var tries = 0; tries < 8; tries++) {
        var s0 = (rnd() * pts.length) | 0;
        if (adj[s0].length) { fire(s0, adj[s0][(rnd() * adj[s0].length) | 0], 0); break; }
      }
      nextFire = t + (1 / SYN.rate) * (0.5 + rnd());
    }

    // Dots, far to near
    var order = proj.slice().sort(function (m, n) { return n.z - m.z; });
    for (i = 0; i < order.length; i++) {
      var q = order[i];
      var fl = q.p.flash * SYN.flash;
      var r = q.p.r * q.f * sc * (1 + fl * 0.25);
      var al = 0.55 + 0.45 * (1 - q.depth);
      ctx.fillStyle = 'rgba(' + COLOR + ',' + al.toFixed(3) + ')';
      ctx.beginPath(); ctx.arc(q.sx, q.sy, r, 0, 6.283); ctx.fill();
      ctx.fillStyle = 'rgba(255,255,255,' + (0.18 * al).toFixed(3) + ')';
      ctx.beginPath(); ctx.arc(q.sx - r * 0.3, q.sy - r * 0.3, r * 0.45, 0, 6.283); ctx.fill();
      if (fl > 0.02) {
        ctx.fillStyle = 'rgba(' + col + ',' + Math.min(1, fl * 0.85 * SYN.bright).toFixed(3) + ')';
        ctx.beginPath(); ctx.arc(q.sx, q.sy, r, 0, 6.283); ctx.fill();
        ctx.strokeStyle = 'rgba(' + col + ',' + Math.min(1, fl * 0.7 * SYN.bright).toFixed(3) + ')';
        ctx.lineWidth = 1.5;
        ctx.beginPath(); ctx.arc(q.sx, q.sy, r + (1 - Math.min(1, q.p.flash)) * SYN.glow * 2.2, 0, 6.283); ctx.stroke();
      }
    }

    // Synapses in flight
    for (i = syn.length - 1; i >= 0; i--) {
      var sy = syn[i], A = proj[sy.a], B = proj[sy.b];
      if (adj[sy.a].indexOf(sy.b) < 0) { syn.splice(i, 1); continue; } // link broke
      var ex = B.sx - A.sx, ey = B.sy - A.sy, len = Math.sqrt(ex * ex + ey * ey) || 1;
      sy.p += SYN.speed * dt / len;
      if (sy.p >= 1) {
        pts[sy.b].flash = 1;
        var chance = SYN.chain * Math.pow(0.72, sy.gen);
        var nb = adj[sy.b].filter(function (n) { return n !== sy.a; });
        for (var c = 0; c < 2 && nb.length; c++) {
          if (rnd() < chance) {
            var pick = (rnd() * nb.length) | 0;
            fire(sy.b, nb[pick], sy.gen + 1);
            nb.splice(pick, 1);
          }
        }
        syn.splice(i, 1);
        continue;
      }
      var hx = A.sx + ex * sy.p, hy = A.sy + ey * sy.p;
      var tp = Math.max(0, sy.p - SYN.trail / len);
      var tx = A.sx + ex * tp, ty = A.sy + ey * tp;
      var fa = Math.min(1, SYN.bright), fm = (A.f + B.f) / 2;
      var g = ctx.createLinearGradient(tx, ty, hx, hy);
      g.addColorStop(0, 'rgba(' + col + ',0)');
      g.addColorStop(1, 'rgba(' + col + ',' + (0.9 * fa).toFixed(3) + ')');
      ctx.strokeStyle = g; ctx.lineWidth = 2.2 * fm * 1.3; ctx.lineCap = 'round';
      ctx.beginPath(); ctx.moveTo(tx, ty); ctx.lineTo(hx, hy); ctx.stroke();
      var gr = SYN.glow * fm * 1.2;
      var rg = ctx.createRadialGradient(hx, hy, 0, hx, hy, gr);
      rg.addColorStop(0, 'rgba(' + col + ',' + (0.95 * fa).toFixed(3) + ')');
      rg.addColorStop(0.35, 'rgba(' + col + ',' + (0.45 * fa).toFixed(3) + ')');
      rg.addColorStop(1, 'rgba(' + col + ',0)');
      ctx.fillStyle = rg; ctx.beginPath(); ctx.arc(hx, hy, gr, 0, 6.283); ctx.fill();
      ctx.fillStyle = 'rgba(' + col + ',' + fa.toFixed(3) + ')';
      ctx.beginPath(); ctx.arc(hx, hy, 2.4 * fm, 0, 6.283); ctx.fill();
    }
  }

  function fire(a, b, gen) {
    syn.push({ a: a, b: b, p: 0, gen: gen });
    pts[a].flash = Math.max(pts[a].flash, gen ? 0.5 : 0.8);
  }

  function loop(now) {
    if (!running) return;
    var dt = Math.min(0.05, (now - last) / 1000) * SPEED;
    last = now;
    draw(dt);
    requestAnimationFrame(loop);
  }

  function update() {
    var should = visible && !document.hidden && cv.offsetParent !== null;
    if (should && !running) {
      running = true;
      last = performance.now();
      requestAnimationFrame(loop);
    } else if (!should) {
      running = false;
    }
  }

  build();
  if (!reduced) {
    hero.addEventListener('mousemove', function (e) {
      var r = hero.getBoundingClientRect();
      tmx = (e.clientX - r.left) / r.width - 0.5;
      tmy = (e.clientY - r.top) / r.height - 0.5;
    });
  }
  window.addEventListener('resize', function () { build(); update(); });
  document.addEventListener('visibilitychange', update);
  if ('IntersectionObserver' in window) {
    new IntersectionObserver(function (e) { visible = e[0].isIntersecting; update(); }).observe(hero);
  }
  update();
})();
