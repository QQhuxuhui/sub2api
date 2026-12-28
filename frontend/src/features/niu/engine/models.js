import * as T from 'three'
// 三个模型星体：各自的造型与颜色，和一条流进牛身的光流
const V = (x, y, z = 0) => new T.Vector3(x, y, z),
  TAU = Math.PI * 2
const rgb = (h) => {
  const v = parseInt(h.slice(1), 16)
  return new T.Vector3((v >> 16) / 255, ((v >> 8) & 255) / 255, (v & 255) / 255)
}
const add = { transparent: true, depthWrite: false, blending: T.AdditiveBlending }

// 每种造型给出：曲线（画成发光细管）与主星位置
const forms = {
  // 迸发：长短不一的光芒从核心射出
  burst() {
    const c = [],
      s = []
    for (let i = 0; i < 12; i++) {
      const a = (i / 12) * TAU + 0.13,
        l = [1, 0.74, 0.9, 0.66][i % 4],
        z = ((i % 3) - 1) * 0.22,
        e = V(Math.cos(a) * l, Math.sin(a) * l, z)
      c.push({ p: [V(Math.cos(a) * 0.17, Math.sin(a) * 0.17, z * 0.2), e], r: 0.062, taper: 1 })
      s.push([e, 0.5])
    }
    return { c, s }
  },
  // 交织：两个三叶结错开 60 度，编成六瓣
  knot() {
    const c = [],
      s = []
    for (let k = 0; k < 2; k++) {
      const p = []
      for (let i = 0; i < 120; i++) {
        const a = (i / 120) * TAU * 2,
          r = 0.64 + 0.36 * Math.cos(a * 1.5),
          q = a + (k * TAU) / 6
        p.push(V(r * Math.cos(q), r * Math.sin(q), Math.sin(a * 1.5) * 0.2))
      }
      c.push({ p, r: 0.056, loop: 1 })
      for (const i of [0, 40, 80]) s.push([p[i], 0.7])
    }
    return { c, s }
  },
  // 四芒：内凹的四角星，正反两面鼓起成晶体
  spark() {
    const c = [],
      s = [],
      o = [],
      f = (a) => {
        const x = Math.cos(a),
          y = Math.sin(a)
        return V(Math.sign(x) * Math.abs(x) ** 2.7, Math.sign(y) * Math.abs(y) ** 2.7)
      }
    for (let i = 0; i < 96; i++) o.push(f((i / 96) * TAU))
    c.push({ p: o, r: 0.036, loop: 1 })
    for (const z of [0.34, -0.34])
      for (let i = 0; i < 8; i++) c.push({ p: [V(0, 0, z), f((i / 8) * TAU)], r: i % 2 ? 0.012 : 0.02 })
    for (let i = 0; i < 4; i++) s.push([f((i / 4) * TAU), 0.9])
    s.push([V(0, 0, 0.34), 0.8])
    return { c, s, fill: o }
  }
}

export class Model extends T.Group {
  constructor({ form, a, b, size = 0.34 }) {
    super()
    const F = forms[form](),
      u = (this.u = { uTime: { value: 0 }, uPx: { value: 1 }, uOn: { value: 0 }, a: { value: rgb(a) }, b: { value: rgb(b) } })
    const G = (this.body = new T.Group())
    G.scale.setScalar(size)
    this.add(G)
    const put = (o, n, to = G) => {
      o.frustumCulled = false
      o.renderOrder = n
      to.add(o)
      return o
    }
    const tube = new T.ShaderMaterial({
      ...add,
      uniforms: u,
      vertexShader:
        'varying vec3 n,v; varying float l; void main(){ l=length(position); n=normalMatrix*normal; vec4 m=modelViewMatrix*vec4(position,1.); v=-m.xyz; gl_Position=projectionMatrix*m; }',
      fragmentShader:
        'uniform vec3 a,b; uniform float uTime,uOn; varying vec3 n,v; varying float l; void main(){ float f=abs(dot(normalize(n),normalize(v))); float w=.72+.28*sin(l*7.-uTime*3.2); vec3 c=mix(b,a,smoothstep(.15,1.,l)); c=mix(c,vec3(1.),pow(f,6.)*.30); gl_FragColor=vec4(c*w,(.30+.7*f*f)*uOn); }'
    })
    const dust = []
    for (const c of F.c) {
      const L = c.p.length > 2 ? new T.CatmullRomCurve3(c.p, !!c.loop) : new T.LineCurve3(c.p[0], c.p[1]),
        g = new T.TubeGeometry(L, c.p.length > 2 ? 140 : 14, c.r, 8, !!c.loop)
      if (c.taper) {
        const q = g.attributes.position,
          m = V(0, 0)
        for (let i = 0; i < q.count; i++) {
          const k = Math.floor(i / 9) / 14
          L.getPoint(k, m)
          const s = 0.35 + 0.85 * Math.sin(Math.min(1, k * 1.15 + 0.12) * Math.PI) ** 0.8
          q.setXYZ(i, m.x + (q.getX(i) - m.x) * s, m.y + (q.getY(i) - m.y) * s, m.z + (q.getZ(i) - m.z) * s)
        }
      }
      put(new T.Mesh(g, tube), 7)
      const n = c.p.length > 2 ? 90 : 16
      for (let i = 0; i < n; i++) {
        const p = L.getPoint(Math.random())
        dust.push([
          p.add(V(Math.random() - 0.5, Math.random() - 0.5, Math.random() - 0.5).multiplyScalar(0.17)),
          Math.random() * 0.16
        ])
      }
    }
    if (F.fill) {
      const s = new T.Shape(F.fill.map((p) => new T.Vector2(p.x, p.y)))
      put(
        new T.Mesh(
          new T.ShapeGeometry(s),
          new T.ShaderMaterial({
            ...add,
            side: T.DoubleSide,
            uniforms: u,
            vertexShader:
              'varying vec2 q; void main(){ q=position.xy; gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.); }',
            fragmentShader:
              'uniform vec3 a,b; uniform float uOn; varying vec2 q; void main(){ gl_FragColor=vec4(mix(b,a,.5+q.y*.5),(.10+.34*exp(-length(q)*3.))*uOn); }'
          })
        ),
        6
      )
    }
    // 主星与环绕的星尘
    for (let i = 0; i < 70; i++) {
      const a = Math.random() * TAU,
        r = 1.25 + Math.random() * 0.4
      dust.push([V(Math.cos(a) * r, (Math.random() - 0.5) * 0.1, Math.sin(a) * r), Math.random() * 0.22])
    }
    const all = [...F.s, ...dust],
      P = new Float32Array(all.length * 3),
      S = new Float32Array(all.length)
    all.forEach(([p, s], i) => {
      P.set([p.x, p.y, p.z], i * 3)
      S[i] = s
    })
    const pg = new T.BufferGeometry()
    pg.setAttribute('position', new T.BufferAttribute(P, 3))
    pg.setAttribute('s', new T.BufferAttribute(S, 1))
    put(
      new T.Points(
        pg,
        new T.ShaderMaterial({
          ...add,
          uniforms: u,
          vertexShader:
            'attribute float s; uniform float uTime,uPx,uOn; varying float g,o; void main(){ g=s; o=uOn*(.7+.3*sin(uTime*2.4+position.x*19.+position.y*11.)); vec4 m=modelViewMatrix*vec4(position,1.); gl_PointSize=uPx*(4.+s*34.)*5./-m.z; gl_Position=projectionMatrix*m; }',
          fragmentShader:
            'uniform vec3 a,b; varying float g,o; void main(){ vec2 q=(gl_PointCoord-.5)*2.; float r=length(q),c=smoothstep(.24,.0,r); float y=(exp(-abs(q.x)*24.)+exp(-abs(q.y)*24.))*smoothstep(1.,.0,r)*step(.25,g)*.7; gl_FragColor=vec4(mix(a,vec3(1.),c)*(c+exp(-r*r*6.)*.5*(1.-r)+y),o*step(r,1.)); }'
        })
      ),
      8
    )
    // 柔光
    const h = (this.halo = put(
      new T.Mesh(
        new T.PlaneGeometry(1, 1),
        new T.ShaderMaterial({
          ...add,
          uniforms: u,
          vertexShader:
            'varying vec2 q; void main(){ q=uv*2.-1.; gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.); }',
          fragmentShader:
            'uniform vec3 a,b; uniform float uOn; varying vec2 q; void main(){ float r=length(q); gl_FragColor=vec4(mix(b,a,r),(exp(-r*r*7.)*.34+exp(-r*r*40.)*.14)*smoothstep(1.,.5,r)*uOn); }'
        })
      ),
      5,
      this
    ))
    h.scale.setScalar(size * 4.4)
    // 引力线：连向下一颗星，光粒带着两边的颜色来回交换
    const n = 60,
      k = new Float32Array(n * 3).map(() => Math.random()),
      fg = new T.BufferGeometry()
    fg.setAttribute('position', new T.BufferAttribute(k, 3))
    this.f = { ...u, p0: { value: V(0, 0) }, p1: { value: V(0, 0) }, p2: { value: V(0, 0) }, c2: { value: rgb(a) } }
    const path = 'uniform vec3 p0,p1,p2; vec3 B(float t){ return mix(mix(p0,p1,t),mix(p1,p2,t),t); }'
    this.flow = new T.Group()
    put(
      new T.Points(
        fg,
        new T.ShaderMaterial({
          ...add,
          uniforms: this.f,
          vertexShader:
            path +
            'uniform float uTime,uPx,uOn; varying float o,t; void main(){ float dir=step(.5,position.z); t=fract(position.x+uTime*(.10+position.y*.07)); t=mix(t,1.-t,dir); vec4 m=viewMatrix*vec4(B(t),1.); o=uOn*smoothstep(.08,.25,t)*smoothstep(.92,.75,t); gl_PointSize=uPx*(1.8+position.y*position.y*3.6)*5./-m.z; gl_Position=projectionMatrix*m; }',
          fragmentShader:
            'uniform vec3 a,c2; varying float o,t; void main(){ float r=length(gl_PointCoord-.5)*2.; gl_FragColor=vec4(mix(mix(a,c2,t),vec3(1.),smoothstep(.4,.0,r)*.7),o*.8*pow(max(0.,1.-r),1.5)); }'
        })
      ),
      6,
      this.flow
    )
    const M = 40,
      lp = new Float32Array(M * 3)
    for (let i = 0; i < M; i++) lp[i * 3] = i / (M - 1)
    const lg = new T.BufferGeometry()
    lg.setAttribute('position', new T.BufferAttribute(lp, 3))
    put(
      new T.Line(
        lg,
        new T.ShaderMaterial({
          ...add,
          uniforms: this.f,
          vertexShader:
            path + 'varying float t; void main(){ t=position.x; gl_Position=projectionMatrix*viewMatrix*vec4(B(t),1.); }',
          fragmentShader:
            'uniform vec3 a,c2; uniform float uOn; varying float t; void main(){ gl_FragColor=vec4(mix(a,c2,t),.26*uOn*smoothstep(.08,.25,t)*smoothstep(.92,.75,t)); }'
        })
      ),
      6,
      this.flow
    )
  }
  update(t, i, cam, next, center, on) {
    this.u.uTime.value = t
    this.u.uOn.value = on
    this.quaternion.copy(cam.quaternion)
    this.body.rotation.set(
      Math.sin(t * 0.5 + i * 2) * 0.22 - 0.12,
      Math.sin(t * 0.42 + i * 1.7) * 0.62,
      i === 1 ? t * 0.16 : Math.sin(t * 0.3 + i) * 0.12
    )
    this.f.p0.value.copy(this.position)
    this.f.p2.value.copy(next.position)
    this.f.c2.value.copy(next.u.a.value)
    this.f.p1.value.lerpVectors(this.position, next.position, 0.5).lerp(center, 0.35)
  }
}
