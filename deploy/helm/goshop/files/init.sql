-- Local development only. Each service gets its own database and its own login, and it
-- cannot connect to the others.
CREATE ROLE user_svc LOGIN PASSWORD 'dev-only';
CREATE ROLE product_svc LOGIN PASSWORD 'dev-only';
CREATE ROLE order_svc LOGIN PASSWORD 'dev-only';
CREATE DATABASE users OWNER user_svc;
CREATE DATABASE products OWNER product_svc;
CREATE DATABASE orders OWNER order_svc;
REVOKE CONNECT ON DATABASE users, products, orders FROM PUBLIC;
