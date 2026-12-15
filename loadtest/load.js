// 80% browsing, 20% buying. Fails when a threshold is missed.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';

const API = `${__ENV.BASE_URL || 'http://localhost:8080'}/api/v1`;
const PEAK = Number(__ENV.RATE || 500); // requests per second
const json = { 'Content-Type': 'application/json' };

export const options = {
  scenarios: {
    shop: {
      executor: 'ramping-arrival-rate',
      startRate: 50, timeUnit: '1s', preAllocatedVUs: 100, maxVUs: 1000,
      stages: [{ target: PEAK, duration: '20s' }, { target: PEAK, duration: '40s' }],
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{kind:browse}': ['p(95)<100'],
    'http_req_duration{kind:order}': ['p(95)<250'],
    dropped_iterations: ['count<100'],
  },
};

function post(path, body, token) {
  const res = http.post(API + path, JSON.stringify(body), { headers: token ? { ...json, Authorization: `Bearer ${token}` } : json });
  if (res.status >= 300) exec.test.abort(`setup: ${path} returned ${res.status}: ${res.body}`);
  return res.json();
}

export function setup() {
  const run = Date.now();
  const admin = post('/auth/login', {
    email: __ENV.ADMIN_EMAIL || 'admin@goshop.local', password: __ENV.ADMIN_PASSWORD || 'admin-dev-only',
  }).access_token;
  const buyer = { email: `load-${run}@example.com`, password: 'password1' };
  post('/auth/register', { ...buyer, name: 'Load test' });
  const token = post('/auth/login', buyer).access_token;
  const category = post('/categories', { name: 'Load test', slug: `load-${run}` }, admin).id;
  const products = [];
  for (let i = 0; i < 50; i++) {
    products.push(post('/products', { category_id: category, name: `Item ${i}`, price: 1000 + i, stock: 1000000 }, admin).id);
  }
  return { token, products };
}

export default function (data) {
  const product = data.products[Math.floor(Math.random() * data.products.length)];
  const dice = Math.random();
  if (dice < 0.5) {
    check(http.get(`${API}/products/${product}`, { tags: { kind: 'browse', name: 'get product' } }), { 'product 200': (r) => r.status === 200 });
  } else if (dice < 0.8) {
    check(http.get(`${API}/products?limit=20&min_price=1000`, { tags: { kind: 'browse', name: 'list products' } }), { 'list 200': (r) => r.status === 200 });
  } else {
    const res = http.post(`${API}/orders`, JSON.stringify({ items: [{ product_id: product, quantity: 1 }] }), {
      headers: { ...json, Authorization: `Bearer ${data.token}`, 'Idempotency-Key': `${exec.vu.idInTest}-${exec.vu.iterationInInstance}-${Date.now()}` },
      tags: { kind: 'order', name: 'create order' },
    });
    check(res, { 'order 201': (r) => r.status === 201 });
  }
}
