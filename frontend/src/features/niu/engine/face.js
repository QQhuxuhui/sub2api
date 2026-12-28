import * as T from 'three'
// 五官：贴在骨骼上的小零件，会眨眼、闭眼、发光
const VS =
  'varying vec3 q; varying vec3 n,v; void main(){ q=position; n=normalize(normalMatrix*normal); vec4 m=modelViewMatrix*vec4(position,1.); v=normalize(-m.xyz); gl_Position=projectionMatrix*m; }'
const FS = {
  eye: `uniform float uOpen,uTime; uniform vec2 uGaze; void main(){ vec2 p=q.xy; float o=clamp(uOpen,0.,1.); if(o<.22){ float a=abs(p.y-(.34-.85*p.x*p.x)); if(a>.17||abs(p.x)>.9) discard; gl_FragColor=vec4(vec3(1.,.90,.72)*(1.-a*2.),1.); return; }
    p.y/=o; float r=length(p); if(r>1.) discard; vec2 g=p-uGaze*.22; vec3 c=mix(vec3(.10,.035,.02),vec3(.55,.20,.05),smoothstep(.15,-.85,g.y)*smoothstep(1.,.35,length(g))); c=mix(c,vec3(1.,.72,.38),smoothstep(.84,.95,r));
    c=mix(c,vec3(1.),smoothstep(.31,.25,length((g-vec2(-.26,.36))*vec2(1.,.9)))); c=mix(c,vec3(1.,.95,.9),smoothstep(.16,.11,length(g-vec2(.30,-.28)))); c+=max(0.,uOpen-1.)*vec3(1.,.5,.15)*.7*(1.-r*.4); gl_FragColor=vec4(c*uDim,1.); }`,
  brow: 'void main(){ float f=dot(n,v); gl_FragColor=vec4(mix(vec3(.9,.45,.18),vec3(.13,.04,.02),smoothstep(.15,.5,f))*uDim,1.); }',
  nos: 'void main(){ float f=dot(n,v); gl_FragColor=vec4(mix(vec3(.75,.38,.2),vec3(.20,.06,.03),smoothstep(.2,.6,f))*uDim,1.); }',
  blush: 'void main(){ float r=length(q.xy); gl_FragColor=vec4(vec3(1.,.22,.20)*uDim,.62*smoothstep(1.,.1,r)); }',
  mouth:
    'uniform float uSmile; void main(){ vec2 p=q.xy; float a=abs(p.y-uSmile*(p.x*p.x*.95-.35)); if(a>.17||abs(p.x)>.86) discard; gl_FragColor=vec4(vec3(.22,.06,.03)*uDim,1.); }',
  core: 'uniform float uTime; void main(){ vec2 p=q.xy*1.05; float r=length(p),s=pow(abs(p.x),.62)+pow(abs(p.y),.62),b=.8+.2*sin(uTime*2.6); vec3 c=vec3(1.,.55,.18)*exp(-r*r*4.)*.55+mix(vec3(1.,.62,.25),vec3(1.,.97,.9),smoothstep(.9,.3,s))*smoothstep(.98,.86,s)*b; gl_FragColor=vec4(c*uDim,1.); }',
  ring: 'void main(){ float f=max(0.,dot(n,normalize(vec3(-.3,.8,.6)))); gl_FragColor=vec4((vec3(.85,.52,.16)*(.35+f*.7)+pow(f,8.)*vec3(1.,.9,.7))*uDim,1.); }'
}
export class Face extends T.Group {
  constructor(d) {
    super()
    this.u = {
      uOpen: { value: 1 },
      uTime: { value: 0 },
      uGaze: { value: new T.Vector2() },
      uDim: { value: 1 },
      uSmile: { value: 1 }
    }
    this.b = {}
    this.brows = []
    const ball = new T.SphereGeometry(1, 40, 28),
      tor = new T.TorusGeometry(1, 0.24, 14, 40),
      n = new T.Vector3(),
      up = new T.Vector3(),
      sd = new T.Vector3(),
      depth = { eye: 0.42, brow: 0.9, nos: 0.5, blush: 0.16, core: 0.16, mouth: 0.22, ring: 1 },
      out = { eye: -0.1, brow: 0.2, nos: -0.1, blush: 0.03, core: 0.03, mouth: 0.02, ring: 0 }
    for (const f of d.feats) {
      const g = (this.b[f.b] ??= this.add(new T.Group()).children.at(-1))
      g.matrixAutoUpdate = false
      const glow = f.t === 'blush' || f.t === 'core',
        m = new T.Mesh(
          f.t === 'ring' ? tor : ball,
          new T.ShaderMaterial({
            uniforms: this.u,
            vertexShader: VS,
            fragmentShader: 'precision highp float; varying vec3 q,n,v; uniform float uDim;\n' + FS[f.t],
            transparent: true,
            depthWrite: !glow,
            blending: glow ? T.AdditiveBlending : T.NormalBlending
          })
        )
      n.set(...f.n)
      up.set(0, 1, 0).addScaledVector(n, -n.y).normalize()
      sd.crossVectors(up, n)
      m.quaternion.setFromRotationMatrix(new T.Matrix4().makeBasis(sd, up, n))
      m.position.set(...f.p).addScaledVector(n, out[f.t] * Math.min(...f.s))
      m.scale.set(f.s[0], f.s[1], (f.t === 'ring' ? f.s[0] : Math.min(...f.s)) * depth[f.t])
      if (f.t === 'brow') {
        m.userData = { q: m.quaternion.clone(), s: f.q, y: m.position.y }
        this.brows.push(m)
      }
      m.frustumCulled = false
      m.renderOrder = glow ? 6 : 3.5
      g.add(m)
    }
  }
  // open 眼睛睁开程度，mood 眉毛：-1 委屈 .. 1 生气
  update(t, M, { open = 1, gx = 0, gy = 0, mood = 0.5, dim = 1, show = 1 }) {
    this.visible = show > 0.01
    for (const k in this.b) {
      this.b[k].matrix.copy(M[k])
      this.b[k].matrixWorldNeedsUpdate = true
    }
    const bl = t % 3.9,
      blink = bl < 0.16 ? Math.abs(bl / 0.08 - 1) : 1
    this.u.uOpen.value = open < 0.3 ? open : Math.min(open, open * blink + 0.23 * (1 - blink))
    this.u.uTime.value = t
    this.u.uGaze.value.set(gx, gy)
    this.u.uDim.value = dim * show
    this.u.uSmile.value = mood < -0.4 ? -0.8 : 1
    const z = new T.Vector3(0, 0, 1),
      r = new T.Quaternion()
    for (const m of this.brows) m.quaternion.copy(m.userData.q).multiply(r.setFromAxisAngle(z, -m.userData.s * 0.42 * mood))
  }
}
