import * as T from 'three'

// 每敲一个字，一颗星从输入框飞向牛
export class Sparks extends T.Points {
  constructor() {
    const n = 48,
      g = new T.BufferGeometry(),
      a = (k, s) => g.setAttribute(k, new T.BufferAttribute(new Float32Array(n * s), s))
    a('position', 3)
    a('to', 3)
    a('at', 1)
    g.attributes.at.array.fill(-99)
    const u = { uTime: { value: 0 }, uPx: { value: 1 } }
    super(
      g,
      new T.ShaderMaterial({
        uniforms: u,
        transparent: true,
        depthWrite: false,
        depthTest: false,
        blending: T.AdditiveBlending,
        vertexShader:
          'attribute vec3 to; attribute float at; uniform float uTime,uPx; varying float o; void main(){ float t=(uTime-at)/1.05; float k=clamp(t,0.,1.); k=k*k*(3.-2.*k); vec3 p=mix(position,to,k); p.y+=sin(k*3.1416)*.38; o=step(0.,t)*step(t,1.)*smoothstep(0.,.1,t)*smoothstep(1.,.86,t); vec4 m=viewMatrix*vec4(p,1.); gl_PointSize=uPx*30.*5./-m.z; gl_Position=projectionMatrix*m; }',
        fragmentShader:
          'varying float o; void main(){ vec2 q=(gl_PointCoord-.5)*2.; float r=length(q),c=smoothstep(.2,.0,r); float y=(exp(-abs(q.x)*22.)+exp(-abs(q.y)*22.))*smoothstep(1.,.0,r)*.7; gl_FragColor=vec4(mix(vec3(1.,.5,.16),vec3(1.),c)*(c+exp(-r*r*7.)*.5+y),o*step(r,1.)); }'
      })
    )
    this.u = u
    this.i = 0
    this.n = n
    this.frustumCulled = false
    this.renderOrder = 12
  }
  fire(a, b, t) {
    const g = this.geometry.attributes,
      i = this.i++ % this.n
    g.position.setXYZ(i, a.x, a.y, a.z)
    g.to.setXYZ(i, b.x, b.y, b.z)
    g.at.setX(i, t)
    g.position.needsUpdate = g.to.needsUpdate = g.at.needsUpdate = true
  }
}
