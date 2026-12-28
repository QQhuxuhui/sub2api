// 牛的渲染：骨骼动作、星点 / 连线 / 小面 / 星尘四层，以及脚下的星系和背后的星云。
import * as T from 'three'
import { Face } from './face.js'
const NB = 21

// 拟人牛：手脚用目标点驱动，可以跑、招手、捂眼、欢呼
function pose(d, t, o) {
  const run = o.run ?? 1,
    w = t * Math.PI * 2,
    S = Math.sin,
    C = Math.cos,
    idle = 1 - run,
    id = {},
    M = []
  d.bones.forEach((b, i) => (id[b[0]] = i))
  const J = (n) => new T.Vector3(...d.bones[id[n]].slice(2)),
    turn = (at, x, y, z) =>
      new T.Matrix4()
        .makeTranslation(at.x, at.y, at.z)
        .multiply(new T.Matrix4().makeRotationFromEuler(new T.Euler(x, y, z, 'YZX')))
        .multiply(new T.Matrix4().makeTranslation(-at.x, -at.y, -at.z))
  const cheer = o.cheer || 0,
    br = S(t * 3.1) * idle,
    R = turn(J('root'), S(w) * 0.07 * run, S(w) * 0.1 * run, -0.13 * run).premultiply(
      new T.Matrix4().makeTranslation(
        0,
        (0.1 * Math.abs(S(w + 0.3)) - 0.02) * run + br * 0.008 + cheer * 0.1 * Math.abs(S(t * 9)),
        0
      )
    )
  M[id.root] = R
  const Ch = (M[id.chest] = R.clone().multiply(
    turn(J('chest'), -S(w) * 0.05 * run + S(t * 1.5) * 0.025 * idle, -S(w) * 0.16 * run, br * 0.012)
  ))
  const Hd = (M[id.head] = Ch.clone().multiply(
    turn(J('head'), S(t * 1.5 + 0.6) * 0.05 * idle + (o.tilt || 0), o.look || 0, 0.1 * run + (o.nod || 0) + S(w * 2) * 0.03 * run)
  ))
  M[id.tail1] = R.clone().multiply(turn(J('tail1'), 0, S(t * 5) * 0.4, 0))
  M[id.tail2] = M[id.tail1].clone().multiply(turn(J('tail2'), 0, S(t * 5 - 0.8) * 0.4, 0))
  M[id.tail3] = M[id.tail2].clone().multiply(turn(J('tail3'), 0, S(t * 5 - 1.6) * 0.4, 0))
  const q = new T.Quaternion(),
    u = new T.Vector3(),
    v = new T.Vector3(),
    seg = (a, b, A, B, i, end) => {
      u.subVectors(b, a)
      v.subVectors(B, A)
      const s = v.length() / u.length()
      u.normalize()
      v.normalize()
      q.setFromUnitVectors(u, v)
      const X = new T.Matrix4().makeRotationFromQuaternion(q),
        k = s - 1,
        s1 = 1 / Math.sqrt(Math.max(0.6, s)) - 1,
        E = new T.Matrix4().set(
          1 + s1 + (k - s1) * u.x * u.x,
          (k - s1) * u.x * u.y,
          (k - s1) * u.x * u.z,
          0,
          (k - s1) * u.y * u.x,
          1 + s1 + (k - s1) * u.y * u.y,
          (k - s1) * u.y * u.z,
          0,
          (k - s1) * u.z * u.x,
          (k - s1) * u.z * u.y,
          1 + s1 + (k - s1) * u.z * u.z,
          0,
          0,
          0,
          0,
          1
        )
      M[i] = new T.Matrix4()
        .makeTranslation(A.x, A.y, A.z)
        .multiply(X)
        .multiply(E)
        .multiply(new T.Matrix4().makeTranslation(-a.x, -a.y, -a.z))
      if (end !== undefined)
        M[end] = new T.Matrix4()
          .makeTranslation(B.x, B.y, B.z)
          .multiply(X)
          .multiply(new T.Matrix4().makeTranslation(-b.x, -b.y, -b.z))
    }
  for (const [s, z, ph] of [
    ['L', 1, 0],
    ['R', -1, 0.5]
  ]) {
    const f = w - ph * Math.PI * 2,
      g = -S(f),
      a = J('aU' + s),
      e = J('aL' + s),
      h = J('aH' + s),
      A = a.clone().applyMatrix4(Ch),
      H = h.clone()
    H.x += (g * 0.26 + 0.06) * run + 0.01 * br
    H.y += (0.14 + 0.12 * g) * run + 0.015 * br
    H.z -= z * 0.08 * run
    H.applyMatrix4(Ch)
    const cov = o.cover ? o.cover[s] : 0,
      wav = o.wave && s === 'R' ? o.wave : 0,
      up = Math.max(cheer, wav)
    if (cov) {
      const c = d.meta.cover,
        G = new T.Vector3(c[0], c[1], c[2] * z).applyMatrix4(Hd),
        k = cov * cov * (3 - 2 * cov)
      H.lerp(G, k)
      H.x += S(k * 3.14) * 0.25
    }
    if (up) {
      const G = new T.Vector3(a.x + 0.22, a.y + 0.62 + cheer * 0.12, a.z + z * (0.4 + 0.12 * S(t * 9))).applyMatrix4(Ch)
      H.lerp(G, up)
    }
    const el = A.clone().lerp(H, 0.5),
      len = A.distanceTo(H),
      rest = a.distanceTo(e) + e.distanceTo(h),
      bend = Math.max(0.05, 0.2 - Math.max(0, len - rest * 0.9) * 0.35)
    el.add(new T.Vector3(-0.05, -0.35, z).applyMatrix4(new T.Matrix4().extractRotation(Ch)).normalize().multiplyScalar(bend))
    seg(a, e, A, el, id['aU' + s])
    seg(e, h, el, H, id['aL' + s], id['aH' + s])
    const l = J('lU' + s),
      n = J('lL' + s),
      t0 = J('lF' + s),
      P = l.clone().applyMatrix4(R),
      Q = t0.clone(),
      c = Math.max(0, C(f))
    Q.x += 0.26 * S(f) * run
    Q.y += 0.2 * c * run
    const kn = P.clone().lerp(Q, 0.5)
    kn.x += 0.05 + 0.1 * c * run
    seg(l, n, P, kn, id['lU' + s])
    seg(n, t0, kn, Q, id['lL' + s])
    M[id['lF' + s]] = new T.Matrix4()
      .makeTranslation(Q.x, Q.y, Q.z)
      .multiply(new T.Matrix4().makeRotationZ((0.45 * S(f) - 0.35 * c) * run))
      .multiply(new T.Matrix4().makeTranslation(-t0.x, -t0.y, -t0.z))
  }
  return M
}
const SKIN = `
uniform mat4 B[${NB}]; uniform float uForm, uTime, uSpread, uLit;
// 从头到尾逐段点亮：0 全暗，1 全亮
uniform vec3 cC,cH; vec3 pal(vec3 a,float c){ return c<1.?mix(a,cC,c):mix(cC,cH,c-1.); }
float lit(float x){ float e=mix(-.1,2.95,uLit); return smoothstep(e+.16,e-.16,x); }
vec3 skin(vec3 p, vec2 bi, float w){ return (B[int(bi.x)]*vec4(p,1.)).xyz*w + (B[int(bi.y)]*vec4(p,1.)).xyz*(1.-w); }
vec3 skinN(vec3 n, vec2 bi, float w){ return normalize(mat3(B[int(bi.x)])*n*w + mat3(B[int(bi.y)])*n*(1.-w)); }
float ease(float x){ x=clamp(x,0.,1.); return x*x*x*(x*(x*6.-15.)+10.); }
vec3 gather(vec3 p, vec4 r){ float k=ease(uForm*1.7-r.w*.7); vec3 s=r.xyz*uSpread;
  float a=uTime*.05+r.w; s.xz=mat2(cos(a),-sin(a),sin(a),cos(a))*s.xz; float q=(1.-k)*k*5.; 
  return mix(s,p,k)+q*vec3(sin(r.w*40.),cos(r.w*31.),sin(r.w*23.))*.35; }
`
const mat = (u, vs, fs, x = {}) =>
  new T.ShaderMaterial({
    uniforms: u,
    vertexShader: SKIN + vs,
    fragmentShader: 'precision highp float;\n' + fs,
    transparent: true,
    depthWrite: false,
    blending: T.AdditiveBlending,
    ...x
  })

export class Bull extends T.Group {
  constructor(d, c = {}) {
    super()
    this.d = d
    const hex = (h) => {
      const v = parseInt(h.slice(1), 16)
      return new T.Vector3((v >> 16) / 255, ((v >> 8) & 255) / 255, (v & 255) / 255)
    }
    this.u = {
      B: { value: Array.from({ length: NB }, () => new T.Matrix4()) },
      uForm: { value: 1 },
      uTime: { value: 0 },
      uSpread: { value: c.spread || 7 },
      uPx: { value: 1 },
      uRes: { value: new T.Vector2(1, 1) },
      uLine: { value: 1 },
      uFace: { value: 1 },
      uDust: { value: 1 },
      uEye: { value: 1 },
      uLit: { value: 1 },
      cC: { value: hex(c.cream || '#ffcf96') },
      cH: { value: hex(c.horn || '#8a3a1c') },
      uFar: { value: 1.7 },
      uW: { value: c.width || 1.1 },
      uA: { value: hex(c.a || '#ff7a1a') },
      cA: { value: hex(c.a || '#ff7a1a') },
      cB: { value: hex(c.b || '#ffd9a0') },
      cR: { value: hex(c.rim || '#7a5cff') },
      uSolid: { value: hex(c.solid || '#07060f') }
    }
    const f = (k, n, s) => {
      const x = d[k],
        a = new Float32Array(x[n].length)
      for (let i = 0; i < a.length; i++) a[i] = x[n][i] / s
      return a
    }
    const rnd = (n, seed) => {
      let s = seed
      const R = () => (s = (s * 16807) % 2147483647) / 2147483647,
        a = new Float32Array(n * 4)
      for (let i = 0; i < n; i++) {
        const r = 0.15 + Math.pow(R(), 0.6),
          th = R() * 6.283,
          y = (R() + R() - 1) * 0.62
        a.set([Math.cos(th) * r, y + 0.12, Math.sin(th) * r, R()], i * 4)
      }
      return a
    }
    const N = d.nodes.p.length / 3,
      np = f('nodes', 'p', 1000),
      nn = f('nodes', 'n', 100),
      nb = f('nodes', 'b', 1),
      nw = f('nodes', 'w', 100),
      nr = rnd(N, 77),
      nc = f('nodes', 'c', 1)
    const geo = (p, n, b, w, r, c = nc) => {
      const g = new T.BufferGeometry()
      const A = (k, a, s) => g.setAttribute(k, new T.BufferAttribute(a, s))
      A('position', p, 3)
      A('nrm', n, 3)
      A('bi', b, 2)
      A('bw', w, 1)
      A('rnd', r, 4)
      A('ct', c, 1)
      return g
    }
    const add = (o, order) => {
      o.frustumCulled = false
      o.renderOrder = order
      this.add(o)
      return o
    }
    // 小面：先写深度遮住背后，再叠一层低多边形微光
    const g = geo(np, nn, nb, nw, nr)
    g.setIndex(d.tris)
    const FV = (
      off
    ) => `attribute vec3 nrm; attribute vec2 bi; attribute float bw,ct; attribute vec4 rnd; uniform vec3 uA; varying vec3 vT; varying vec3 vP; varying vec3 vN; varying float vY;
      void main(){ vec3 p=skin(position-nrm*${off},bi,bw); p=gather(p,rnd); vY=lit(position.y); vT=pal(uA,ct); vN=normalMatrix*skinN(nrm,bi,bw); vec4 m=modelViewMatrix*vec4(p,1.); vP=m.xyz; gl_Position=projectionMatrix*m; }`
    this.solid = add(
      new T.Mesh(
        g,
        mat(
          this.u,
          FV('.022'),
          `uniform vec3 uSolid; uniform float uForm,uFace; varying vec3 vP; varying vec3 vN; void main(){ if(uForm*uFace<.985) discard; gl_FragColor=vec4(uSolid,.92); }`,
          { depthWrite: true, blending: T.NormalBlending, side: T.DoubleSide }
        )
      ),
      1
    )
    add(
      new T.Mesh(
        g,
        mat(
          this.u,
          FV('.012'),
          `uniform vec3 cA,cB,cR; uniform float uFace,uTime,uForm; varying vec3 vP; varying vec3 vN,vT; varying float vY;
      void main(){ vec3 n=normalize(cross(dFdx(vP),dFdy(vP))); vec3 v=normalize(-vP); float rim=pow(1.-abs(dot(normalize(vN),v)),2.2);
      float k=max(0.,dot(n,normalize(vec3(-.28,.62,.75)))); float b=max(0.,dot(n,normalize(vec3(.8,-.3,.2))));
      float ks=max(0.,dot(normalize(vN),normalize(vec3(-.28,.62,.75)))); vec3 c=vT*(mix(k,ks,.72)*.58+.22)+cR*b*.14+mix(vT,cB,.4)*rim*.34; gl_FragColor=vec4(c*uFace*mix(.16,1.,vY)*smoothstep(.9,1.,uForm),1.); }`,
          { side: T.DoubleSide }
        )
      ),
      2
    )
    // 星尘：贴着皮肤，迎光处亮、轮廓处最亮
    const dn = d.dust.p.length / 3
    add(
      new T.Points(
        geo(f('dust', 'p', 1000), f('dust', 'n', 100), f('dust', 'b', 1), f('dust', 'w', 100), rnd(dn, 991), f('dust', 'c', 1)),
        mat(
          this.u,
          `
      attribute vec3 nrm; attribute vec2 bi; attribute float bw,ct; attribute vec4 rnd; uniform float uPx,uDust; uniform vec3 cA,cB,cR; varying vec4 vC;
      void main(){ vec3 p=gather(skin(position+nrm*.004,bi,bw),rnd); vec3 n=normalize(normalMatrix*skinN(nrm,bi,bw)); vec4 m=modelViewMatrix*vec4(p,1.); vec3 v=normalize(-m.xyz);
      float f=dot(n,v), rim=pow(1.-abs(f),2.4), k=max(0.,dot(n,normalize(vec3(-.28,.62,.75)))); float vis=mix(1.,smoothstep(-.12,.1,f),smoothstep(.9,1.,uForm));
      float tw=.7+.3*sin(uTime*3.+rnd.w*90.); vec3 c=mix(pal(cA,ct),cB,k*k+rim*.4); c=mix(c,cR,max(0.,-n.y)*.75+max(0.,n.x)*.25);
      vC=vec4(c,(.10+rim*.95+k*k*.55)*tw*vis*uDust*mix(.55,1.,uForm)*.75*mix(.42,1.,lit(position.y))); gl_PointSize=uPx*(1.5+rnd.w*rnd.w*2.4+rim*.9)*5./-m.z; gl_Position=projectionMatrix*m; }`,
          `varying vec4 vC; void main(){ float r=length(gl_PointCoord-.5)*2.; gl_FragColor=vec4(vC.rgb,vC.a*smoothstep(1.,.1,r)); }`
        )
      ),
      3
    )
    // 连线：每条边一个面向镜头的细带，信号沿线流动
    const E = d.edges.length / 2,
      ig = new T.InstancedBufferGeometry()
    ig.instanceCount = E
    ig.setAttribute('position', new T.BufferAttribute(new Float32Array([0, -1, 0, 1, -1, 0, 1, 1, 0, 0, 1, 0]), 3))
    ig.setIndex([0, 1, 2, 0, 2, 3])
    for (const [e, s] of [
      ['a', 0],
      ['b', 1]
    ])
      for (const [k, src, n] of [
        ['P', np, 3],
        ['N', nn, 3],
        ['R', nr, 4]
      ]) {
        const a = new Float32Array(E * n)
        for (let i = 0; i < E; i++) for (let j = 0; j < n; j++) a[i * n + j] = src[d.edges[i * 2 + s] * n + j]
        ig.setAttribute(e + k, new T.InstancedBufferAttribute(a, n))
      }
    for (const [e, s] of [
      ['a', 0],
      ['b', 1]
    ]) {
      const a = new Float32Array(E * 3)
      for (let i = 0; i < E; i++) {
        const j = d.edges[i * 2 + s]
        a.set([nb[j * 2], nb[j * 2 + 1], nw[j]], i * 3)
      }
      ig.setAttribute(e + 'B', new T.InstancedBufferAttribute(a, 3))
    }
    add(
      new T.Mesh(
        ig,
        mat(
          this.u,
          `
      attribute vec3 aP,aN,aB,bP,bN,bB; attribute vec4 aR,bR; uniform vec2 uRes; uniform float uW; varying float vT,vS,vF,vL,vK;
      void main(){ vec3 a=gather(skin(aP+aN*.006,aB.xy,aB.z),aR), b=gather(skin(bP+bN*.006,bB.xy,bB.z),bR); vec4 ma=modelViewMatrix*vec4(a,1.), mb=modelViewMatrix*vec4(b,1.);
      vec3 n=normalize(normalMatrix*(skinN(aN,aB.xy,aB.z)+skinN(bN,bB.xy,bB.z))); float f=dot(n,normalize(-ma.xyz));
      vF=mix(1.,smoothstep(-.10,.14,f),smoothstep(.9,1.,uForm)); vF*=mix(.26,1.,lit(mix(aP.y,bP.y,position.x))); vK=pow(1.-abs(f),2.); vL=length(a-b); vT=position.x; vS=fract(aR.w*7.13+bR.w*3.7);
      vec4 ca=projectionMatrix*ma, cb=projectionMatrix*mb; vec2 q=(cb.xy/cb.w-ca.xy/ca.w)*uRes; q=normalize(q+1e-6); vec4 c=mix(ca,cb,position.x);
      c.xy+=vec2(-q.y,q.x)*position.y*uW*clamp(6./c.w,.7,2.2)/uRes*c.w; gl_Position=c; }`,
          `uniform vec3 cA,cB; uniform float uTime,uLine,uForm,uFar; varying float vT,vS,vF,vL,vK;
      void main(){ float base=.30+.5*vK; float far=mix(smoothstep(uFar,uFar*.12,vL),1.,step(.99,uForm)); float p=fract(uTime*.35+vS*9.); float d=vT-p*2.2+.6; float pulse=step(.72,vS)*exp(-d*d*60.);
      vec3 c=mix(cA,cB,vK*.7)*base+cB*pulse*2.; gl_FragColor=vec4(c,far*vF*uLine); }`,
          { side: T.DoubleSide }
        )
      ),
      4
    )
    // 星：节点与特征处的主星
    const big = new Float32Array(N).map((_, i) => (i < d.keys ? 1 : i % 9 === 0 ? 0.45 : 0.12 + ((i * 37) % 10) / 60))
    const sg = geo(np, nn, nb, nw, nr)
    sg.setAttribute('big', new T.BufferAttribute(big, 1))
    add(
      new T.Points(
        sg,
        mat(
          this.u,
          `
      attribute vec3 nrm; attribute vec2 bi; attribute float bw,big; attribute vec4 rnd; uniform float uPx,uEye; varying float vA,vG;
      void main(){ vec3 p=gather(skin(position+nrm*.012,bi,bw),rnd); vec3 n=normalize(normalMatrix*skinN(nrm,bi,bw)); vec4 m=modelViewMatrix*vec4(p,1.); float f=dot(n,normalize(-m.xyz));
      vA=mix(1.,smoothstep(-.2,.12,f),smoothstep(.9,1.,uForm))*(.75+.25*sin(uTime*2.+rnd.w*70.)); float eye=step(1.2,big); vA*=mix(1.,min(1.,uEye),eye)*mix(.5,1.,lit(position.y)); vG=big; gl_PointSize=uPx*(7.+big*34.*mix(1.,.35+.65*uEye,eye))*5./-m.z; gl_Position=projectionMatrix*m; }`,
          `uniform vec3 cA,cB; varying float vA,vG; void main(){ vec2 q=(gl_PointCoord-.5)*2.; float r=length(q); float core=smoothstep(max(.10,.34-vG*.2),.0,r), halo=exp(-r*r*5.)*(1.-r)*.55; 
      float ray=(exp(-abs(q.x)*26.)+exp(-abs(q.y)*26.))*smoothstep(1.,.0,r)*step(.4,vG)*.8; gl_FragColor=vec4(mix(cA,vec3(1.),core)*(core*1.3+halo*(.4+vG))+cB*ray,vA*step(r,1.)); }`
        )
      ),
      5
    )
    this.face = new Face(d)
    this.add(this.face)
  }
  set(t, o) {
    this.M = pose(this.d, t, o)
    this.M.forEach((m, i) => this.u.B.value[i].copy(m))
  }
  foot(s, out) {
    const i = this.d.bones.findIndex((b) => b[0] === 'lF' + s)
    return out.set(0.08, 0.02, s === 'L' ? 0.3 : -0.3).applyMatrix4(this.M[i])
  }
}

// 星系：旋臂粒子盘，蹄声落下时荡开涟漪
export function galaxy(c) {
  const n = c.n || 52000,
    p = new Float32Array(n * 3),
    k = new Float32Array(n * 4),
    G = () => (Math.random() + Math.random() + Math.random() - 1.5) / 1.5
  for (let i = 0; i < n; i++) {
    const r = 0.25 + Math.pow(Math.random(), 1.35) * (c.r || 11),
      arm = i % 3,
      loose = Math.random() < 0.22
    const a = loose ? Math.random() * 6.283 : arm * 2.0944 + Math.log(r + 0.35) * 2.3 + G() * (0.62 / (r * 0.22 + 0.8))
    p.set([r, a, G() * (0.1 + r * 0.035)], i * 3)
    k.set([Math.random(), Math.random(), loose ? 0 : 1, G()], i * 4)
  }
  const g = new T.BufferGeometry()
  g.setAttribute('position', new T.BufferAttribute(p, 3))
  g.setAttribute('k', new T.BufferAttribute(k, 4))
  const hex = (h) => {
    const v = parseInt(h.slice(1), 16)
    return new T.Vector3((v >> 16) / 255, ((v >> 8) & 255) / 255, (v & 255) / 255)
  }
  const u = {
    uTime: { value: 0 },
    uPx: { value: 1 },
    uA: { value: 1 },
    hit: { value: Array.from({ length: 6 }, () => new T.Vector4(0, 0, -99, 0)) },
    c0: { value: hex(c.core) },
    c1: { value: hex(c.mid) },
    c2: { value: hex(c.out) }
  }
  const o = new T.Points(
    g,
    new T.ShaderMaterial({
      uniforms: u,
      transparent: true,
      depthWrite: false,
      blending: T.AdditiveBlending,
      vertexShader: `
    attribute vec4 k; uniform float uTime,uPx,uA; uniform vec4 hit[6]; uniform vec3 c0,c1,c2; varying vec4 v;
    void main(){ float r=position.x, a=position.y+uTime*.16/(r*.35+.6); vec3 p=vec3(cos(a)*r,position.z-.03,sin(a)*r); float e=0.;
    for(int i=0;i<6;i++){ float t=uTime-hit[i].z; if(t>0.&&t<2.6){ float d=length(p.xz-hit[i].xy); float w=exp(-pow((d-t*2.1)*4.5,2.))*exp(-t*1.5)*hit[i].w; e+=w; p.y+=w*.20; float s=exp(-d*d*16.)*exp(-t*2.6)*k.x*hit[i].w; p.y+=s*(1.8*t-1.1*t*t)*1.5; p.xz+=normalize(p.xz-hit[i].xy+1e-4)*s*t*.9; e+=s*1.6; } }
    vec4 m=modelViewMatrix*vec4(p,1.); vec3 c=mix(c0,c1,smoothstep(.3,2.8,r)); c=mix(c,c2,smoothstep(2.5,8.,r+k.w)); c=mix(c,vec3(1.),step(.97,k.y)*.7);
    float cloud=step(.93,k.x)*k.z; float dotty=cloud>0.?0.:1.; v=vec4(c*(1.+min(e,1.)*1.6*dotty), uA*(cloud>0.?.020*smoothstep(.5,2.6,r):(.22+.5*k.y*k.y)*smoothstep(.1,1.6,r+.35))*smoothstep(12.,6.,r)+min(e,.8)*.35*dotty); 
    gl_PointSize=uPx*(cloud>0.?70.:1.3+k.y*k.y*k.y*4.2+e*2.)*5./-m.z; gl_Position=projectionMatrix*m; }`,
      fragmentShader: `
    varying vec4 v; void main(){ float r=length(gl_PointCoord-.5)*2.; gl_FragColor=vec4(v.rgb,v.a*pow(max(0.,1.-r),1.6)); }`
    })
  )
  o.frustumCulled = false
  o.renderOrder = 0
  let i = 0
  o.hit = (x, z, t, s = 1) => u.hit.value[i++ % 6].set(x, z, t, s)
  o.u = u
  return o
}

// 天幕：域扭曲噪声画出的星云
export function sky(c) {
  const hex = (h) => {
    const v = parseInt(h.slice(1), 16)
    return new T.Vector3((v >> 16) / 255, ((v >> 8) & 255) / 255, (v & 255) / 255)
  }
  const u = {
    uTime: { value: 0 },
    g: { value: hex(c.ground) },
    a: { value: hex(c.a) },
    b: { value: hex(c.b) },
    uK: { value: c.k ?? 1 }
  }
  const o = new T.Mesh(
    new T.SphereGeometry(60, 48, 32),
    new T.ShaderMaterial({
      side: T.BackSide,
      depthWrite: false,
      depthTest: false,
      uniforms: u,
      vertexShader: 'varying vec3 d; void main(){ d=position; gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.); }',
      fragmentShader: `
    precision highp float; varying vec3 d; uniform float uTime,uK; uniform vec3 g,a,b;
    float h(vec3 p){ p=fract(p*.3183+.1); p*=17.; return fract(p.x*p.y*p.z*(p.x+p.y+p.z)); }
    float n(vec3 x){ vec3 i=floor(x),f=fract(x); f=f*f*(3.-2.*f); return mix(mix(mix(h(i),h(i+vec3(1,0,0)),f.x),mix(h(i+vec3(0,1,0)),h(i+vec3(1,1,0)),f.x),f.y),mix(mix(h(i+vec3(0,0,1)),h(i+vec3(1,0,1)),f.x),mix(h(i+vec3(0,1,1)),h(i+vec3(1,1,1)),f.x),f.y),f.z); }
    float F(vec3 p){ float s=0.,w=.5; for(int i=0;i<5;i++){ s+=w*n(p); p=p*2.03+7.1; w*=.5; } return s; }
    void main(){ vec3 p=normalize(d)*2.4; float q=F(p+uTime*.012); float r=F(p*1.3+q*2.2+3.); float s=F(p*2.2-r*1.6+9.);
      vec3 c=g+a*pow(smoothstep(.38,.86,r),1.6)*.85*uK+b*pow(smoothstep(.42,.86,s*.6+q*.5),2.)*.7*uK; c*=1.-.55*smoothstep(.45,.7,F(p*3.1+20.))*.8;
      vec3 z=normalize(d)*90.; vec3 id=floor(z); float st=h(id+3.3); float l=length(fract(z)-.5); c+=step(.985,st)*smoothstep(.34,.0,l)*(.35+.65*h(id))*mix(vec3(1.),vec3(.75,.85,1.),h(id+9.));
      gl_FragColor=vec4(c,1.); }`
    })
  )
  o.renderOrder = -1
  o.frustumCulled = false
  o.u = u
  return o
}
