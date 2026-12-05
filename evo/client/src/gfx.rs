//! The WebGPU renderer. Game code draws with the same little vocabulary it always had (circles,
//! rings, lines, paths, text...) on `G`; nothing is drawn right away. Shapes are batched into one
//! vertex buffer and drawn once a frame by `shader.wgsl`: discs, rings and ellipses are signed
//! distance fields, text comes from a glyph atlas, and fog of war and the pond's caustics are
//! full screen fragment shaders.
use crate::util::*;
use bytemuck::{Pod, Zeroable};
use std::cell::RefCell;
use std::collections::HashMap;
use wasm_bindgen::JsCast;
use web_sys::{CanvasRenderingContext2d, HtmlCanvasElement};

const MSAA: u32 = 4;
const ATLAS: u32 = 2048;
const MAX_EYES: usize = 512;

#[repr(C)]
#[derive(Clone, Copy, Pod, Zeroable)]
struct V {
    pos: [f32; 2],
    uv: [f32; 2],
    col: [f32; 4],
    prm: [f32; 4],
}

#[repr(C)]
#[derive(Clone, Copy, Pod, Zeroable)]
struct FxU {
    size: [f32; 2],
    dpr: f32,
    t: f32,
    cam: [f32; 2],
    zoom: f32,
    count: f32,
    eyes: [[f32; 4]; MAX_EYES],
}

#[derive(Clone, Copy, PartialEq)]
enum Fx {
    Fog,
    Caustic,
}

struct Seg {
    start: u32,
    end: u32,
    scissor: Option<[u32; 4]>,
    fx: Option<Fx>,
}

#[derive(Clone, Copy)]
struct Glyph {
    x: u32,
    y: u32,
    w: u32,
    h: u32,
    tw: f64, // text width in device pixels
}

#[derive(Hash, PartialEq, Eq)]
struct GlyphKey {
    text: String,
    px: u32,
    bold: bool,
    color: u32,
    outline: Option<(u32, u32)>,
}

struct Atlas {
    ctx: CanvasRenderingContext2d,
    cache: HashMap<GlyphKey, Glyph>,
    cx: u32,
    cy: u32,
    row: u32,
    dirty: Option<[u32; 4]>,
}

struct Gpu {
    // kept alive for as long as the device is: the browser ties its GPU connection to them
    _instance: wgpu::Instance,
    _adapter: wgpu::Adapter,
    surface: wgpu::Surface<'static>,
    device: wgpu::Device,
    queue: wgpu::Queue,
    config: wgpu::SurfaceConfiguration,
    msaa: wgpu::TextureView,
    batch_pipe: wgpu::RenderPipeline,
    fog_pipe: wgpu::RenderPipeline,
    caustic_pipe: wgpu::RenderPipeline,
    batch_bind: wgpu::BindGroup,
    batch_u: wgpu::Buffer,
    fx_bufs: [wgpu::Buffer; 2],
    fx_binds: [wgpu::BindGroup; 2],
    vbuf: wgpu::Buffer,
    ibuf: wgpu::Buffer,
    vcap: usize,
    icap: usize,
    atlas_tex: wgpu::Texture,
}

struct Inner {
    gpu: Gpu,
    canvas: HtmlCanvasElement,
    size: (f64, f64),
    dpr: f64,
    verts: Vec<V>,
    idx: Vec<u32>,
    segs: Vec<Seg>,
    seg_start: u32,
    scissor: Option<[u32; 4]>,
    // canvas-like state
    tf: (f64, f64, f64), // scale, then offset
    stack: Vec<(f64, f64, f64)>,
    alpha: f64,
    fill: (u32, f64),
    stroke: (u32, f64, f64), // colour, line width, alpha
    path: Vec<(f64, f64)>,
    path_closed: bool,
    atlas: Atlas,
    fog: Vec<[f32; 4]>,
    caustic: Option<([f32; 2], f32, f32, f32)>,
}

pub struct G {
    inner: RefCell<Inner>,
}

fn rgb(c: u32) -> [f32; 3] {
    [((c >> 16) & 255) as f32 / 255.0, ((c >> 8) & 255) as f32 / 255.0, (c & 255) as f32 / 255.0]
}

fn create_canvas() -> Result<HtmlCanvasElement, String> {
    document().create_element("canvas").map_err(|_| "no canvas".to_string())?.dyn_into::<HtmlCanvasElement>().map_err(|_| "no canvas".to_string())
}

impl G {
    pub async fn new(canvas: HtmlCanvasElement) -> Result<G, String> {
        if js_sys::Reflect::get(&window().navigator(), &"gpu".into()).map(|v| v.is_undefined()).unwrap_or(true) {
            return Err("This browser has no WebGPU. Try a recent Chrome, Edge or Safari.".into());
        }
        let instance = wgpu::Instance::new(wgpu::InstanceDescriptor { backends: wgpu::Backends::BROWSER_WEBGPU, ..wgpu::InstanceDescriptor::new_without_display_handle() });
        let surface = instance.create_surface(wgpu::SurfaceTarget::Canvas(canvas.clone())).map_err(|e| format!("WebGPU surface: {e}"))?;
        let adapter = instance
            .request_adapter(&wgpu::RequestAdapterOptions { compatible_surface: Some(&surface), ..Default::default() })
            .await
            .map_err(|e| format!("No WebGPU adapter: {e}"))?;
        let (device, queue) = adapter.request_device(&wgpu::DeviceDescriptor::default()).await.map_err(|e| format!("WebGPU device: {e}"))?;
        let caps = surface.get_capabilities(&adapter);
        let format = caps.formats.iter().copied().find(|f| f.remove_srgb_suffix() == *f).unwrap_or(caps.formats[0]);
        let alpha_mode = if caps.alpha_modes.contains(&wgpu::CompositeAlphaMode::PreMultiplied) { wgpu::CompositeAlphaMode::PreMultiplied } else { caps.alpha_modes[0] };
        let (pw, ph) = (canvas.width().max(1), canvas.height().max(1));
        let config = wgpu::SurfaceConfiguration {
            usage: wgpu::TextureUsages::RENDER_ATTACHMENT,
            format,
            color_space: wgpu::SurfaceColorSpace::Auto,
            width: pw,
            height: ph,
            present_mode: wgpu::PresentMode::AutoVsync,
            desired_maximum_frame_latency: 2,
            alpha_mode,
            view_formats: vec![],
        };
        surface.configure(&device, &config);

        let module = device.create_shader_module(wgpu::ShaderModuleDescriptor { label: Some("evo"), source: wgpu::ShaderSource::Wgsl(include_str!("shader.wgsl").into()) });
        let atlas_tex = device.create_texture(&wgpu::TextureDescriptor {
            label: Some("glyphs"),
            size: wgpu::Extent3d { width: ATLAS, height: ATLAS, depth_or_array_layers: 1 },
            mip_level_count: 1,
            sample_count: 1,
            dimension: wgpu::TextureDimension::D2,
            format: wgpu::TextureFormat::Rgba8Unorm,
            usage: wgpu::TextureUsages::TEXTURE_BINDING | wgpu::TextureUsages::COPY_DST | wgpu::TextureUsages::RENDER_ATTACHMENT,
            view_formats: &[],
            texture_binding_view_dimension: None,
        });
        let atlas_view = atlas_tex.create_view(&Default::default());
        let sampler = device.create_sampler(&wgpu::SamplerDescriptor { mag_filter: wgpu::FilterMode::Linear, min_filter: wgpu::FilterMode::Linear, ..Default::default() });
        let batch_u = device.create_buffer(&wgpu::BufferDescriptor { label: Some("u"), size: 16, usage: wgpu::BufferUsages::UNIFORM | wgpu::BufferUsages::COPY_DST, mapped_at_creation: false });
        let batch_layout = device.create_bind_group_layout(&wgpu::BindGroupLayoutDescriptor {
            label: Some("batch"),
            entries: &[
                wgpu::BindGroupLayoutEntry { binding: 0, visibility: wgpu::ShaderStages::VERTEX_FRAGMENT, ty: wgpu::BindingType::Buffer { ty: wgpu::BufferBindingType::Uniform, has_dynamic_offset: false, min_binding_size: None }, count: None },
                wgpu::BindGroupLayoutEntry {
                    binding: 1,
                    visibility: wgpu::ShaderStages::FRAGMENT,
                    ty: wgpu::BindingType::Texture { sample_type: wgpu::TextureSampleType::Float { filterable: true }, view_dimension: wgpu::TextureViewDimension::D2, multisampled: false },
                    count: None,
                },
                wgpu::BindGroupLayoutEntry { binding: 2, visibility: wgpu::ShaderStages::FRAGMENT, ty: wgpu::BindingType::Sampler(wgpu::SamplerBindingType::Filtering), count: None },
            ],
        });
        let batch_bind = device.create_bind_group(&wgpu::BindGroupDescriptor {
            label: Some("batch"),
            layout: &batch_layout,
            entries: &[
                wgpu::BindGroupEntry { binding: 0, resource: batch_u.as_entire_binding() },
                wgpu::BindGroupEntry { binding: 1, resource: wgpu::BindingResource::TextureView(&atlas_view) },
                wgpu::BindGroupEntry { binding: 2, resource: wgpu::BindingResource::Sampler(&sampler) },
            ],
        });
        let fx_layout = device.create_bind_group_layout(&wgpu::BindGroupLayoutDescriptor {
            label: Some("fx"),
            entries: &[wgpu::BindGroupLayoutEntry { binding: 0, visibility: wgpu::ShaderStages::FRAGMENT, ty: wgpu::BindingType::Buffer { ty: wgpu::BufferBindingType::Uniform, has_dynamic_offset: false, min_binding_size: None }, count: None }],
        });
        let mk_fx_buf = || device.create_buffer(&wgpu::BufferDescriptor { label: Some("fx"), size: std::mem::size_of::<FxU>() as u64, usage: wgpu::BufferUsages::UNIFORM | wgpu::BufferUsages::COPY_DST, mapped_at_creation: false });
        let fx_bufs = [mk_fx_buf(), mk_fx_buf()];
        let mk_fx_bind = |b: &wgpu::Buffer| device.create_bind_group(&wgpu::BindGroupDescriptor { label: Some("fx"), layout: &fx_layout, entries: &[wgpu::BindGroupEntry { binding: 0, resource: b.as_entire_binding() }] });
        let fx_binds = [mk_fx_bind(&fx_bufs[0]), mk_fx_bind(&fx_bufs[1])];

        let blend = wgpu::BlendState {
            color: wgpu::BlendComponent { src_factor: wgpu::BlendFactor::One, dst_factor: wgpu::BlendFactor::OneMinusSrcAlpha, operation: wgpu::BlendOperation::Add },
            alpha: wgpu::BlendComponent { src_factor: wgpu::BlendFactor::One, dst_factor: wgpu::BlendFactor::OneMinusSrcAlpha, operation: wgpu::BlendOperation::Add },
        };
        let target = [Some(wgpu::ColorTargetState { format, blend: Some(blend), write_mask: wgpu::ColorWrites::ALL })];
        let multisample = wgpu::MultisampleState { count: MSAA, mask: !0, alpha_to_coverage_enabled: false };
        let attrs = wgpu::vertex_attr_array![0 => Float32x2, 1 => Float32x2, 2 => Float32x4, 3 => Float32x4];
        let batch_pl = device.create_pipeline_layout(&wgpu::PipelineLayoutDescriptor { label: None, bind_group_layouts: &[Some(&batch_layout)], immediate_size: 0 });
        let fx_pl = device.create_pipeline_layout(&wgpu::PipelineLayoutDescriptor { label: None, bind_group_layouts: &[Some(&fx_layout)], immediate_size: 0 });
        let batch_pipe = device.create_render_pipeline(&wgpu::RenderPipelineDescriptor {
            label: Some("batch"),
            layout: Some(&batch_pl),
            vertex: wgpu::VertexState {
                module: &module,
                entry_point: Some("vs_main"),
                compilation_options: Default::default(),
                buffers: &[Some(wgpu::VertexBufferLayout { array_stride: std::mem::size_of::<V>() as u64, step_mode: wgpu::VertexStepMode::Vertex, attributes: &attrs })],
            },
            fragment: Some(wgpu::FragmentState { module: &module, entry_point: Some("fs_main"), compilation_options: Default::default(), targets: &target }),
            primitive: wgpu::PrimitiveState::default(),
            depth_stencil: None,
            multisample,
            multiview_mask: None,
            cache: None,
        });
        let mk_fx_pipe = |entry: &str| {
            device.create_render_pipeline(&wgpu::RenderPipelineDescriptor {
                label: Some(entry),
                layout: Some(&fx_pl),
                vertex: wgpu::VertexState { module: &module, entry_point: Some("vs_fx"), compilation_options: Default::default(), buffers: &[] },
                fragment: Some(wgpu::FragmentState { module: &module, entry_point: Some(entry), compilation_options: Default::default(), targets: &target }),
                primitive: wgpu::PrimitiveState::default(),
                depth_stencil: None,
                multisample,
                multiview_mask: None,
                cache: None,
            })
        };
        let fog_pipe = mk_fx_pipe("fs_fog");
        let caustic_pipe = mk_fx_pipe("fs_caustic");

        let vcap = 1 << 16;
        let icap = 1 << 17;
        let vbuf = device.create_buffer(&wgpu::BufferDescriptor { label: Some("v"), size: (vcap * std::mem::size_of::<V>()) as u64, usage: wgpu::BufferUsages::VERTEX | wgpu::BufferUsages::COPY_DST, mapped_at_creation: false });
        let ibuf = device.create_buffer(&wgpu::BufferDescriptor { label: Some("i"), size: (icap * 4) as u64, usage: wgpu::BufferUsages::INDEX | wgpu::BufferUsages::COPY_DST, mapped_at_creation: false });
        let msaa = make_msaa(&device, format, pw, ph);

        let acanvas = create_canvas()?;
        acanvas.set_width(ATLAS);
        acanvas.set_height(ATLAS);
        let opts = js_sys::Object::new();
        let _ = js_sys::Reflect::set(&opts, &"willReadFrequently".into(), &true.into());
        let actx = acanvas.get_context_with_context_options("2d", &opts).ok().flatten().and_then(|c| c.dyn_into::<CanvasRenderingContext2d>().ok()).ok_or("no 2d context for the glyph atlas")?;

        let gpu = Gpu { _instance: instance, _adapter: adapter, surface, device, queue, config, msaa, batch_pipe, fog_pipe, caustic_pipe, batch_bind, batch_u, fx_bufs, fx_binds, vbuf, ibuf, vcap, icap, atlas_tex };
        Ok(G {
            inner: RefCell::new(Inner {
                gpu,
                canvas,
                size: (1.0, 1.0),
                dpr: 1.0,
                verts: Vec::new(),
                idx: Vec::new(),
                segs: Vec::new(),
                seg_start: 0,
                scissor: None,
                tf: (1.0, 0.0, 0.0),
                stack: Vec::new(),
                alpha: 1.0,
                fill: (0, 1.0),
                stroke: (0, 1.0, 1.0),
                path: Vec::new(),
                path_closed: false,
                atlas: Atlas { ctx: actx, cache: HashMap::new(), cx: 0, cy: 0, row: 0, dirty: None },
                fog: Vec::new(),
                caustic: None,
            }),
        })
    }

    // ---- frame ------------------------------------------------------------------------------
    /// start a frame: match the canvas to the window (`w` x `h` CSS pixels) and forget last frame's shapes
    pub fn begin(&self, w: f64, h: f64, dpr: f64) {
        self.inner.borrow_mut().begin(w, h, dpr);
    }

    /// draw the frame
    pub fn present(&self) {
        self.inner.borrow_mut().present();
    }

    // ---- state -------------------------------------------------------------------------------
    pub fn fill_style(&self, color: u32, a: f64) {
        self.inner.borrow_mut().fill = (color, a);
    }
    pub fn stroke_style(&self, lw: f64, color: u32, a: f64) {
        self.inner.borrow_mut().stroke = (color, lw, a);
    }
    pub fn set_alpha(&self, a: f64) {
        self.inner.borrow_mut().alpha = a;
    }
    pub fn save(&self) {
        let mut i = self.inner.borrow_mut();
        let tf = i.tf;
        i.stack.push(tf);
    }
    pub fn restore(&self) {
        let mut i = self.inner.borrow_mut();
        if let Some(tf) = i.stack.pop() {
            i.tf = tf;
        }
    }
    pub fn translate(&self, x: f64, y: f64) {
        let mut i = self.inner.borrow_mut();
        i.tf.1 += i.tf.0 * x;
        i.tf.2 += i.tf.0 * y;
    }
    pub fn scale(&self, k: f64) {
        self.inner.borrow_mut().tf.0 *= k;
    }
    /// keep everything after this inside the rectangle (screen coordinates, ignores save/restore)
    pub fn clip_rect(&self, x: f64, y: f64, w: f64, h: f64) {
        self.inner.borrow_mut().clip(Some((x, y, w, h)));
    }
    pub fn clip_reset(&self) {
        self.inner.borrow_mut().clip(None);
    }

    // ---- shapes ------------------------------------------------------------------------------
    pub fn circle(&self, x: f64, y: f64, r: f64, color: u32, a: f64) {
        let mut i = self.inner.borrow_mut();
        i.fill = (color, a);
        i.disc(x, y, r, color, a);
    }
    pub fn ring(&self, x: f64, y: f64, r: f64, lw: f64, color: u32, a: f64) {
        let mut i = self.inner.borrow_mut();
        i.stroke = (color, lw, a);
        i.ring(x, y, r, lw, color, a);
    }
    pub fn line(&self, x0: f64, y0: f64, x1: f64, y1: f64, lw: f64, color: u32, a: f64) {
        let mut i = self.inner.borrow_mut();
        i.stroke = (color, lw, a);
        let pts = [(x0, y0), (x1, y1)];
        i.stroke_pts(&pts, false, lw, color, a);
    }
    pub fn tri(&self, p: [(f64, f64); 3], color: u32, a: f64) {
        let mut i = self.inner.borrow_mut();
        i.fill = (color, a);
        i.fill_pts(&p, color, a);
    }
    /// full width and height
    pub fn ellipse(&self, x: f64, y: f64, w: f64, h: f64, color: u32, a: f64) {
        let mut i = self.inner.borrow_mut();
        i.fill = (color, a);
        i.ellipse(x, y, w / 2.0, h / 2.0, color, a);
    }
    pub fn rect(&self, x: f64, y: f64, w: f64, h: f64, color: u32, a: f64) {
        let mut i = self.inner.borrow_mut();
        i.fill = (color, a);
        i.fill_pts(&[(x, y), (x + w, y), (x + w, y + h), (x, y + h)], color, a);
    }
    pub fn stroke_rect(&self, x: f64, y: f64, w: f64, h: f64) {
        let mut i = self.inner.borrow_mut();
        let (c, lw, a) = i.stroke;
        i.stroke_pts(&[(x, y), (x + w, y), (x + w, y + h), (x, y + h)], true, lw, c, a);
    }
    /// set the current path; `fill` and `stroke` then draw it with the current styles
    pub fn path(&self, pts: &[(f64, f64)], close: bool) {
        let mut i = self.inner.borrow_mut();
        i.path.clear();
        i.path.extend_from_slice(pts);
        i.path_closed = close;
    }
    /// a quadratic curve flattened into the current path
    pub fn quad_path(&self, a: (f64, f64), c: (f64, f64), b: (f64, f64)) {
        let pts: Vec<(f64, f64)> = (0..=12)
            .map(|k| {
                let t = k as f64 / 12.0;
                let u = 1.0 - t;
                (u * u * a.0 + 2.0 * u * t * c.0 + t * t * b.0, u * u * a.1 + 2.0 * u * t * c.1 + t * t * b.1)
            })
            .collect();
        self.path(&pts, false);
    }
    pub fn fill(&self) {
        let mut i = self.inner.borrow_mut();
        let (c, a) = i.fill;
        let pts = std::mem::take(&mut i.path);
        i.fill_pts(&pts, c, a);
        i.path = pts;
    }
    pub fn stroke(&self) {
        let mut i = self.inner.borrow_mut();
        let (c, lw, a) = i.stroke;
        let pts = std::mem::take(&mut i.path);
        let closed = i.path_closed;
        i.stroke_pts(&pts, closed, lw, c, a);
        i.path = pts;
    }

    // ---- text --------------------------------------------------------------------------------
    pub fn text(&self, s: &str, x: f64, y: f64, size: f64, bold: bool, color: u32, align: &str, outline: Option<(u32, f64)>) {
        self.inner.borrow_mut().text(s, x, y, size, bold, color, align, outline);
    }
    /// multi-line, centred on y
    pub fn text_lines(&self, s: &str, x: f64, y: f64, size: f64, bold: bool, color: u32, align: &str, outline: Option<(u32, f64)>) {
        let lines: Vec<&str> = s.split('\n').collect();
        let lh = size * 1.25;
        let top = y - lh * (lines.len() as f64 - 1.0) / 2.0;
        for (i, l) in lines.iter().enumerate() {
            self.text(l, x, top + i as f64 * lh, size, bold, color, align, outline);
        }
    }
    /// width of a line of text in CSS pixels
    pub fn measure(&self, s: &str, size: f64) -> f64 {
        let i = self.inner.borrow();
        i.atlas.ctx.set_font(&format!("{}px system-ui, sans-serif", size));
        i.atlas.ctx.measure_text(s).map(|m| m.width()).unwrap_or(0.0)
    }

    // ---- shader effects ----------------------------------------------------------------------
    /// shade the screen except for soft holes around `eyes` (screen x, y, radius)
    pub fn fog(&self, eyes: &[(f64, f64, f64)]) {
        let mut i = self.inner.borrow_mut();
        i.fog = eyes.iter().take(MAX_EYES).map(|e| [e.0 as f32, e.1 as f32, e.2 as f32, 0.0]).collect();
        i.flush();
        i.segs.push(Seg { start: 0, end: 0, scissor: None, fx: Some(Fx::Fog) });
    }
    /// drifting caustic light across the pond floor, tiling every `period` world units
    pub fn caustics(&self, cam: (f64, f64), zoom: f64, t: f64, period: f64) {
        let mut i = self.inner.borrow_mut();
        i.caustic = Some(([cam.0 as f32, cam.1 as f32], zoom as f32, t as f32, period as f32));
        i.flush();
        i.segs.push(Seg { start: 0, end: 0, scissor: None, fx: Some(Fx::Caustic) });
    }
}

fn make_msaa(device: &wgpu::Device, format: wgpu::TextureFormat, w: u32, h: u32) -> wgpu::TextureView {
    device
        .create_texture(&wgpu::TextureDescriptor {
            label: Some("msaa"),
            size: wgpu::Extent3d { width: w, height: h, depth_or_array_layers: 1 },
            mip_level_count: 1,
            sample_count: MSAA,
            dimension: wgpu::TextureDimension::D2,
            format,
            usage: wgpu::TextureUsages::RENDER_ATTACHMENT,
            view_formats: &[],
            texture_binding_view_dimension: None,
        })
        .create_view(&Default::default())
}

impl Inner {
    fn begin(&mut self, w: f64, h: f64, dpr: f64) {
        let (pw, ph) = (((w * dpr) as u32).max(1), ((h * dpr) as u32).max(1));
        if self.canvas.width() != pw || self.canvas.height() != ph {
            self.canvas.set_width(pw);
            self.canvas.set_height(ph);
        }
        let g = &mut self.gpu;
        if g.config.width != pw || g.config.height != ph {
            g.config.width = pw;
            g.config.height = ph;
            g.surface.configure(&g.device, &g.config);
            g.msaa = make_msaa(&g.device, g.config.format, pw, ph);
        }
        self.size = (w, h);
        self.dpr = dpr;
        self.verts.clear();
        self.idx.clear();
        self.segs.clear();
        self.seg_start = 0;
        self.scissor = None;
        self.tf = (1.0, 0.0, 0.0);
        self.stack.clear();
        self.alpha = 1.0;
        self.fog.clear();
        self.caustic = None;
        // the glyph atlas is a cache: start over when it is getting full
        let a = &mut self.atlas;
        if a.cy + a.row > ATLAS * 3 / 4 {
            a.ctx.clear_rect(0.0, 0.0, ATLAS as f64, ATLAS as f64);
            a.cache.clear();
            a.cx = 0;
            a.cy = 0;
            a.row = 0;
        }
    }

    /// close the run of shapes drawn so far into a draw call
    fn flush(&mut self) {
        let end = self.idx.len() as u32;
        if end > self.seg_start {
            self.segs.push(Seg { start: self.seg_start, end, scissor: self.scissor, fx: None });
            self.seg_start = end;
        }
    }

    fn clip(&mut self, r: Option<(f64, f64, f64, f64)>) {
        self.flush();
        self.scissor = r.map(|(x, y, w, h)| {
            let d = self.dpr;
            let (pw, ph) = (self.gpu.config.width as f64, self.gpu.config.height as f64);
            let x0 = (x * d).clamp(0.0, pw).round();
            let y0 = (y * d).clamp(0.0, ph).round();
            let x1 = ((x + w) * d).clamp(0.0, pw).round();
            let y1 = ((y + h) * d).clamp(0.0, ph).round();
            [x0 as u32, y0 as u32, (x1 - x0).max(0.0) as u32, (y1 - y0).max(0.0) as u32]
        });
    }

    fn pt(&self, x: f64, y: f64) -> [f32; 2] {
        [(self.tf.0 * x + self.tf.1) as f32, (self.tf.0 * y + self.tf.2) as f32]
    }

    fn quad(&mut self, p: [[f32; 2]; 4], uv: [[f32; 2]; 4], col: [f32; 4], prm: [f32; 4]) {
        let b = self.verts.len() as u32;
        for k in 0..4 {
            self.verts.push(V { pos: p[k], uv: uv[k], col, prm });
        }
        self.idx.extend_from_slice(&[b, b + 1, b + 2, b, b + 2, b + 3]);
    }

    fn color(&self, c: u32, a: f64) -> [f32; 4] {
        let c = rgb(c);
        [c[0], c[1], c[2], (a * self.alpha).clamp(0.0, 1.0) as f32]
    }

    /// a quad around a point for the distance field shapes: `uv` is the offset from the centre in pixels
    fn sdf_quad(&mut self, cx: f32, cy: f32, ex: f32, ey: f32, col: [f32; 4], prm: [f32; 4]) {
        self.quad(
            [[cx - ex, cy - ey], [cx + ex, cy - ey], [cx + ex, cy + ey], [cx - ex, cy + ey]],
            [[-ex, -ey], [ex, -ey], [ex, ey], [-ex, ey]],
            col,
            prm,
        );
    }

    fn disc(&mut self, x: f64, y: f64, r: f64, color: u32, a: f64) {
        let [cx, cy] = self.pt(x, y);
        let r = (r.max(0.01) * self.tf.0) as f32;
        let e = r + 2.0;
        let col = self.color(color, a);
        self.sdf_quad(cx, cy, e, e, col, [1.0, r, 0.0, 0.0]);
    }

    fn ring(&mut self, x: f64, y: f64, r: f64, lw: f64, color: u32, a: f64) {
        let [cx, cy] = self.pt(x, y);
        let r = (r.max(0.01) * self.tf.0) as f32;
        let hw = (lw * self.tf.0 / 2.0) as f32;
        let e = r + hw + 2.0;
        let col = self.color(color, a);
        self.sdf_quad(cx, cy, e, e, col, [2.0, r, hw, 0.0]);
    }

    /// rx, ry are the semi axes
    fn ellipse(&mut self, x: f64, y: f64, rx: f64, ry: f64, color: u32, a: f64) {
        let [cx, cy] = self.pt(x, y);
        let (rx, ry) = ((rx.max(0.01) * self.tf.0) as f32, (ry.max(0.01) * self.tf.0) as f32);
        let col = self.color(color, a);
        self.sdf_quad(cx, cy, rx + 2.0, ry + 2.0, col, [3.0, rx, ry, 0.0]);
    }

    /// fill a simple polygon (convex or not) by ear clipping
    fn fill_pts(&mut self, pts: &[(f64, f64)], color: u32, a: f64) {
        let n = pts.len();
        if n < 3 {
            return;
        }
        let col = self.color(color, a);
        let p: Vec<[f32; 2]> = pts.iter().map(|q| self.pt(q.0, q.1)).collect();
        let base = self.verts.len() as u32;
        for q in &p {
            self.verts.push(V { pos: *q, uv: [0.0; 2], col, prm: [0.0; 4] });
        }
        if n == 3 {
            self.idx.extend_from_slice(&[base, base + 1, base + 2]);
            return;
        }
        if n == 4 && is_convex(&p) {
            self.idx.extend_from_slice(&[base, base + 1, base + 2, base, base + 2, base + 3]);
            return;
        }
        ear_clip(&p, base, &mut self.idx);
    }

    /// a mitered polyline as one strip of triangles, so translucent strokes don't darken at joints
    fn stroke_pts(&mut self, pts: &[(f64, f64)], closed: bool, lw: f64, color: u32, a: f64) {
        let hw = (lw * self.tf.0 / 2.0).max(0.25) as f32;
        let col = self.color(color, a);
        let mut p: Vec<[f32; 2]> = Vec::with_capacity(pts.len());
        for q in pts {
            let v = self.pt(q.0, q.1);
            if p.last().is_none_or(|l| (l[0] - v[0]).abs() > 1e-4 || (l[1] - v[1]).abs() > 1e-4) {
                p.push(v);
            }
        }
        if closed && p.len() > 1 && (p[0][0] - p[p.len() - 1][0]).abs() < 1e-4 && (p[0][1] - p[p.len() - 1][1]).abs() < 1e-4 {
            p.pop();
        }
        let n = p.len();
        if n < 2 {
            return;
        }
        let dir = |a: [f32; 2], b: [f32; 2]| {
            let (dx, dy) = (b[0] - a[0], b[1] - a[1]);
            let l = (dx * dx + dy * dy).sqrt().max(1e-6);
            [dx / l, dy / l]
        };
        let base = self.verts.len() as u32;
        for i in 0..n {
            let prev = if i > 0 { Some(p[i - 1]) } else if closed { Some(p[n - 1]) } else { None };
            let next = if i + 1 < n { Some(p[i + 1]) } else if closed { Some(p[0]) } else { None };
            let n0 = prev.map(|q| dir(q, p[i]));
            let n1 = next.map(|q| dir(p[i], q));
            let (d0, d1) = match (n0, n1) {
                (Some(a), Some(b)) => (a, b),
                (Some(a), None) => (a, a),
                (None, Some(b)) => (b, b),
                _ => unreachable!(),
            };
            let (a, b) = ([-d0[1], d0[0]], [-d1[1], d1[0]]);
            let (mx, my) = (a[0] + b[0], a[1] + b[1]);
            let ml = (mx * mx + my * my).sqrt();
            let off = if ml < 1e-4 {
                [a[0] * hw, a[1] * hw]
            } else {
                let m = [mx / ml, my / ml];
                let k = hw / (m[0] * a[0] + m[1] * a[1]).max(0.4);
                [m[0] * k, m[1] * k]
            };
            self.verts.push(V { pos: [p[i][0] + off[0], p[i][1] + off[1]], uv: [0.0; 2], col, prm: [0.0; 4] });
            self.verts.push(V { pos: [p[i][0] - off[0], p[i][1] - off[1]], uv: [0.0; 2], col, prm: [0.0; 4] });
        }
        let segs = if closed { n } else { n - 1 };
        for i in 0..segs {
            let (a, b) = (base + 2 * i as u32, base + 2 * ((i + 1) % n) as u32);
            self.idx.extend_from_slice(&[a, a + 1, b, a + 1, b + 1, b]);
        }
    }

    fn text(&mut self, s: &str, x: f64, y: f64, size: f64, bold: bool, color: u32, align: &str, outline: Option<(u32, f64)>) {
        if s.is_empty() {
            return;
        }
        let dpr = self.dpr;
        let px = (size * self.tf.0 * dpr).round().max(1.0) as u32;
        let pad = outline.map_or(0.0, |o| o.1 * self.tf.0 * dpr / 2.0).ceil() as u32 + 2;
        let key = GlyphKey { text: s.to_string(), px, bold, color, outline: outline.map(|o| (o.0, (o.1 * self.tf.0 * dpr * 4.0).round() as u32)) };
        let glyph = match self.atlas.cache.get(&key) {
            Some(g) => *g,
            None => {
                let ctx = &self.atlas.ctx;
                ctx.set_font(&format!("{}{}px system-ui, sans-serif", if bold { "bold " } else { "" }, px));
                let tw = ctx.measure_text(s).map(|m| m.width()).unwrap_or(0.0);
                let w = tw.ceil() as u32 + pad * 2;
                let h = (px as f64 * 1.4).ceil() as u32 + pad * 2;
                if w > ATLAS || h > ATLAS {
                    return;
                }
                let a = &mut self.atlas;
                if a.cx + w > ATLAS {
                    a.cy += a.row;
                    a.cx = 0;
                    a.row = 0;
                }
                if a.cy + h > ATLAS {
                    // out of room mid frame: start over (text already queued this frame may glitch once)
                    a.ctx.clear_rect(0.0, 0.0, ATLAS as f64, ATLAS as f64);
                    a.cache.clear();
                    a.cx = 0;
                    a.cy = 0;
                    a.row = 0;
                }
                let (gx, gy) = (a.cx, a.cy);
                a.cx += w;
                a.row = a.row.max(h);
                let ctx = &a.ctx;
                ctx.set_font(&format!("{}{}px system-ui, sans-serif", if bold { "bold " } else { "" }, px));
                ctx.set_text_align("left");
                ctx.set_text_baseline("middle");
                let (tx, ty) = ((gx + pad) as f64, gy as f64 + h as f64 / 2.0);
                if let Some((oc, ow)) = outline {
                    ctx.set_line_join("round");
                    ctx.set_line_width(ow * self.tf.0 * dpr);
                    ctx.set_stroke_style_str(&css(oc, 1.0));
                    let _ = ctx.stroke_text(s, tx, ty);
                }
                ctx.set_fill_style_str(&css(color, 1.0));
                let _ = ctx.fill_text(s, tx, ty);
                a.dirty = Some(match a.dirty {
                    Some(d) => [d[0].min(gx), d[1].min(gy), d[2].max(gx + w), d[3].max(gy + h)],
                    None => [gx, gy, gx + w, gy + h],
                });
                let g = Glyph { x: gx, y: gy, w, h, tw };
                a.cache.insert(key, g);
                g
            }
        };
        let [sx, sy] = self.pt(x, y);
        let frac = match align {
            "center" => 0.5,
            "right" | "end" => 1.0,
            _ => 0.0,
        };
        // snap to device pixels so the text stays crisp
        let left = (((sx as f64 * dpr) - glyph.tw * frac - pad as f64).round() / dpr) as f32;
        let top = (((sy as f64 * dpr) - glyph.h as f64 / 2.0).round() / dpr) as f32;
        let (qw, qh) = (glyph.w as f32 / dpr as f32, glyph.h as f32 / dpr as f32);
        let k = ATLAS as f32;
        let (u0, v0, u1, v1) = (glyph.x as f32 / k, glyph.y as f32 / k, (glyph.x + glyph.w) as f32 / k, (glyph.y + glyph.h) as f32 / k);
        let col = [1.0, 1.0, 1.0, (self.alpha as f32).clamp(0.0, 1.0)];
        self.quad([[left, top], [left + qw, top], [left + qw, top + qh], [left, top + qh]], [[u0, v0], [u1, v0], [u1, v1], [u0, v1]], col, [4.0, 0.0, 0.0, 0.0]);
    }

    fn present(&mut self) {
        self.flush();
        let (w, h) = self.size;
        // glyphs drawn into the atlas this frame
        if let Some(d) = self.atlas.dirty.take() {
            let (x, y, dw, dh) = (d[0], d[1], (d[2] - d[0]).min(ATLAS), (d[3] - d[1]).min(ATLAS));
            if let Ok(img) = self.atlas.ctx.get_image_data(x as i32, y as i32, dw as i32, dh as i32) {
                // read back unpremultiplied; the shader wants premultiplied
                let mut px = img.data().0;
                for p in px.chunks_exact_mut(4) {
                    let a = p[3] as u32;
                    p[0] = (p[0] as u32 * a / 255) as u8;
                    p[1] = (p[1] as u32 * a / 255) as u8;
                    p[2] = (p[2] as u32 * a / 255) as u8;
                }
                self.gpu.queue.write_texture(
                    wgpu::TexelCopyTextureInfo { texture: &self.gpu.atlas_tex, mip_level: 0, origin: wgpu::Origin3d { x, y, z: 0 }, aspect: wgpu::TextureAspect::All },
                    &px,
                    wgpu::TexelCopyBufferLayout { offset: 0, bytes_per_row: Some(dw * 4), rows_per_image: Some(dh) },
                    wgpu::Extent3d { width: dw, height: dh, depth_or_array_layers: 1 },
                );
            }
        }
        let g = &mut self.gpu;
        g.queue.write_buffer(&g.batch_u, 0, bytemuck::bytes_of(&[w as f32, h as f32, self.dpr as f32, 0.0f32]));
        if self.verts.len() > g.vcap {
            g.vcap = self.verts.len().next_power_of_two();
            g.vbuf = g.device.create_buffer(&wgpu::BufferDescriptor { label: Some("v"), size: (g.vcap * std::mem::size_of::<V>()) as u64, usage: wgpu::BufferUsages::VERTEX | wgpu::BufferUsages::COPY_DST, mapped_at_creation: false });
        }
        if self.idx.len() > g.icap {
            g.icap = self.idx.len().next_power_of_two();
            g.ibuf = g.device.create_buffer(&wgpu::BufferDescriptor { label: Some("i"), size: (g.icap * 4) as u64, usage: wgpu::BufferUsages::INDEX | wgpu::BufferUsages::COPY_DST, mapped_at_creation: false });
        }
        if !self.verts.is_empty() {
            g.queue.write_buffer(&g.vbuf, 0, bytemuck::cast_slice(&self.verts));
            g.queue.write_buffer(&g.ibuf, 0, bytemuck::cast_slice(&self.idx));
        }
        let dpr = self.dpr as f32;
        if self.segs.iter().any(|s| s.fx == Some(Fx::Fog)) {
            let mut f = FxU::zeroed();
            f.size = [w as f32, h as f32];
            f.dpr = dpr;
            for (k, e) in self.fog.iter().enumerate() {
                f.eyes[k] = *e;
            }
            f.count = self.fog.len() as f32;
            g.queue.write_buffer(&g.fx_bufs[0], 0, bytemuck::bytes_of(&f));
        }
        if let Some((cam, zoom, t, period)) = self.caustic {
            let mut f = FxU::zeroed();
            f.size = [w as f32, h as f32];
            f.dpr = dpr;
            f.t = t;
            f.cam = cam;
            f.zoom = zoom;
            f.eyes[0] = [period, 0.0, 0.0, 0.0];
            g.queue.write_buffer(&g.fx_bufs[1], 0, bytemuck::bytes_of(&f));
        }
        let frame = match g.surface.get_current_texture() {
            wgpu::CurrentSurfaceTexture::Success(t) | wgpu::CurrentSurfaceTexture::Suboptimal(t) => t,
            other => {
                web_sys::console::log_1(&format!("surface texture not ready: {}", match other { wgpu::CurrentSurfaceTexture::Timeout => "timeout", wgpu::CurrentSurfaceTexture::Occluded => "occluded", wgpu::CurrentSurfaceTexture::Outdated => "outdated", _ => "other" }).into());
                g.surface.configure(&g.device, &g.config);
                return;
            }
        };
        let view = frame.texture.create_view(&Default::default());
        let mut enc = g.device.create_command_encoder(&Default::default());
        {
            let mut pass = enc.begin_render_pass(&wgpu::RenderPassDescriptor {
                label: Some("evo"),
                color_attachments: &[Some(wgpu::RenderPassColorAttachment {
                    view: &g.msaa,
                    depth_slice: None,
                    resolve_target: Some(&view),
                    ops: wgpu::Operations { load: wgpu::LoadOp::Clear(wgpu::Color::TRANSPARENT), store: wgpu::StoreOp::Discard },
                })],
                depth_stencil_attachment: None,
                timestamp_writes: None,
                occlusion_query_set: None,
                multiview_mask: None,
            });
            let (pw, ph) = (g.config.width, g.config.height);
            for s in &self.segs {
                match s.scissor {
                    Some([x, y, sw, sh]) => pass.set_scissor_rect(x.min(pw), y.min(ph), sw.min(pw.saturating_sub(x)), sh.min(ph.saturating_sub(y))),
                    None => pass.set_scissor_rect(0, 0, pw, ph),
                }
                match s.fx {
                    Some(Fx::Fog) => {
                        pass.set_pipeline(&g.fog_pipe);
                        pass.set_bind_group(0, &g.fx_binds[0], &[]);
                        pass.draw(0..3, 0..1);
                    }
                    Some(Fx::Caustic) => {
                        pass.set_pipeline(&g.caustic_pipe);
                        pass.set_bind_group(0, &g.fx_binds[1], &[]);
                        pass.draw(0..3, 0..1);
                    }
                    None => {
                        pass.set_pipeline(&g.batch_pipe);
                        pass.set_bind_group(0, &g.batch_bind, &[]);
                        pass.set_vertex_buffer(0, g.vbuf.slice(..));
                        pass.set_index_buffer(g.ibuf.slice(..), wgpu::IndexFormat::Uint32);
                        pass.draw_indexed(s.start..s.end, 0, 0..1);
                    }
                }
            }
        }
        g.queue.submit(Some(enc.finish()));
        g.queue.present(frame);
    }
}

fn is_convex(p: &[[f32; 2]]) -> bool {
    let n = p.len();
    let mut sign = 0.0f32;
    for i in 0..n {
        let (a, b, c) = (p[i], p[(i + 1) % n], p[(i + 2) % n]);
        let cr = (b[0] - a[0]) * (c[1] - b[1]) - (b[1] - a[1]) * (c[0] - b[0]);
        if cr.abs() < 1e-6 {
            continue;
        }
        if sign == 0.0 {
            sign = cr.signum();
        } else if cr.signum() != sign {
            return false;
        }
    }
    true
}

fn ear_clip(p: &[[f32; 2]], base: u32, out: &mut Vec<u32>) {
    let n = p.len();
    let area: f32 = (0..n).map(|i| p[i][0] * p[(i + 1) % n][1] - p[(i + 1) % n][0] * p[i][1]).sum();
    let mut idx: Vec<usize> = if area >= 0.0 { (0..n).collect() } else { (0..n).rev().collect() };
    let cross = |a: [f32; 2], b: [f32; 2], c: [f32; 2]| (b[0] - a[0]) * (c[1] - a[1]) - (b[1] - a[1]) * (c[0] - a[0]);
    let mut guard = 0;
    while idx.len() > 3 && guard < n * n {
        guard += 1;
        let m = idx.len();
        let mut clipped = false;
        for k in 0..m {
            let (ia, ib, ic) = (idx[(k + m - 1) % m], idx[k], idx[(k + 1) % m]);
            let (a, b, c) = (p[ia], p[ib], p[ic]);
            if cross(a, b, c) <= 1e-7 {
                continue;
            }
            let inside = idx.iter().any(|&j| {
                if j == ia || j == ib || j == ic {
                    return false;
                }
                let q = p[j];
                cross(a, b, q) >= 0.0 && cross(b, c, q) >= 0.0 && cross(c, a, q) >= 0.0
            });
            if inside {
                continue;
            }
            out.extend_from_slice(&[base + ia as u32, base + ib as u32, base + ic as u32]);
            idx.remove(k);
            clipped = true;
            break;
        }
        if !clipped {
            // degenerate (self touching): fan out what is left
            for k in 1..idx.len() - 1 {
                out.extend_from_slice(&[base + idx[0] as u32, base + idx[k] as u32, base + idx[k + 1] as u32]);
            }
            return;
        }
    }
    if idx.len() == 3 {
        out.extend_from_slice(&[base + idx[0] as u32, base + idx[1] as u32, base + idx[2] as u32]);
    }
}
