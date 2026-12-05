// evo's shaders. Everything is premultiplied alpha, positions are CSS pixels.

// ---- the batched 2D pipeline: signed distance shapes + text from the glyph atlas --------------
struct U {
    size: vec2<f32>,
    dpr: f32,
    _pad: f32,
}
@group(0) @binding(0) var<uniform> u: U;
@group(0) @binding(1) var atlas: texture_2d<f32>;
@group(0) @binding(2) var samp: sampler;

struct VIn {
    @location(0) pos: vec2<f32>,
    @location(1) uv: vec2<f32>,
    @location(2) color: vec4<f32>,
    @location(3) prm: vec4<f32>,
}
struct VOut {
    @builtin(position) p: vec4<f32>,
    @location(0) uv: vec2<f32>,
    @location(1) color: vec4<f32>,
    @location(2) prm: vec4<f32>,
}

@vertex
fn vs_main(v: VIn) -> VOut {
    var o: VOut;
    o.p = vec4<f32>(v.pos.x / u.size.x * 2.0 - 1.0, 1.0 - v.pos.y / u.size.y * 2.0, 0.0, 1.0);
    o.uv = v.uv;
    o.color = v.color;
    o.prm = v.prm;
    return o;
}

@fragment
fn fs_main(i: VOut) -> @location(0) vec4<f32> {
    let kind = u32(i.prm.x + 0.5);
    let aa = 1.0 / u.dpr;
    var cov = 1.0;
    switch kind {
        case 1u: { // disc: uv is the offset from the centre, prm.y the radius
            let d = length(i.uv) - i.prm.y;
            cov = clamp(0.5 - d / aa, 0.0, 1.0);
        }
        case 2u: { // ring: prm.y radius of the centre line, prm.z half the line width
            let d = abs(length(i.uv) - i.prm.y) - i.prm.z;
            cov = clamp(0.5 - d / aa, 0.0, 1.0);
        }
        case 3u: { // ellipse: prm.yz the semi axes
            let r = max(i.prm.yz, vec2<f32>(0.001));
            let k0 = length(i.uv / r);
            let k1 = max(length(i.uv / (r * r)), 0.000001);
            let d = k0 * (k0 - 1.0) / k1;
            cov = clamp(0.5 - d / aa, 0.0, 1.0);
        }
        case 4u: { // text: already rasterised, premultiplied, with its own colour
            let t = textureSampleLevel(atlas, samp, i.uv, 0.0);
            return t * i.color.a;
        }
        default: {}
    }
    let a = i.color.a * cov;
    return vec4<f32>(i.color.rgb * a, a);
}

// ---- full screen effects: fog of war and the pond's caustics -----------------------------------
struct Fx {
    size: vec2<f32>,
    dpr: f32,
    t: f32,
    cam: vec2<f32>,
    zoom: f32,
    count: f32,
    eyes: array<vec4<f32>, 512>, // x, y, radius in screen pixels
}
@group(0) @binding(0) var<uniform> fx: Fx;

@vertex
fn vs_fx(@builtin(vertex_index) vi: u32) -> @builtin(position) vec4<f32> {
    let p = vec2<f32>(f32((vi << 1u) & 2u), f32(vi & 2u));
    return vec4<f32>(p * 2.0 - 1.0, 0.0, 1.0);
}

// everything of ours that can see cuts a soft hole in the shade; holes stack like destination-out did
@fragment
fn fs_fog(@builtin(position) fc: vec4<f32>) -> @location(0) vec4<f32> {
    let p = fc.xy / fx.dpr;
    var keep = 1.0;
    let n = u32(fx.count);
    for (var k = 0u; k < n; k = k + 1u) {
        let e = fx.eyes[k];
        let d = distance(p, e.xy);
        let hole = clamp((e.z - d) / (e.z * 0.45), 0.0, 1.0);
        keep = keep * (1.0 - hole);
    }
    let a = 0.55 * keep;
    return vec4<f32>(vec3<f32>(6.0, 14.0, 10.0) / 255.0 * a, a);
}

const TAU: f32 = 6.28318530718;

// tileable water caustics (after Dave Hoskins), so the pattern joins up where the world wraps
fn caustic(uv: vec2<f32>, time: f32) -> f32 {
    let p = fract(uv) * TAU - 250.0;
    var i = p;
    var c = 1.0;
    let inten = 0.005;
    for (var n = 0; n < 5; n = n + 1) {
        let t = time * (1.0 - 3.5 / f32(n + 1));
        i = p + vec2<f32>(cos(t - i.x) + sin(t + i.y), sin(t - i.y) + cos(t + i.x));
        c = c + 1.0 / length(vec2<f32>(p.x / (sin(i.x + t) / inten), p.y / (cos(i.y + t) / inten)));
    }
    c = c / 5.0;
    c = 1.17 - pow(c, 1.4);
    return pow(abs(c), 8.0);
}

@fragment
fn fs_caustic(@builtin(position) fc: vec4<f32>) -> @location(0) vec4<f32> {
    let p = fc.xy / fx.dpr;
    let world = fx.cam + (p - fx.size * 0.5) / fx.zoom;
    let period = fx.eyes[0].x; // world size / tiles across it
    let c = clamp(caustic(world / period, fx.t * 0.35), 0.0, 1.0);
    let a = c * 0.16;
    return vec4<f32>(vec3<f32>(0.18, 0.84, 0.75) * a, a);
}
