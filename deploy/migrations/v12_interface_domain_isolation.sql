-- 接口测试模块领域隔离
-- 为接口用例、执行结果、Proto 文件、证书增加 domain_id 字段
-- 存量数据默认归属领域 1，后续新建数据写入当前领域

ALTER TABLE bdopsflow_api_tests ADD COLUMN domain_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE bdopsflow_api_test_results ADD COLUMN domain_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE bdopsflow_proto_files ADD COLUMN domain_id INTEGER NOT NULL DEFAULT 1;
ALTER TABLE bdopsflow_certificates ADD COLUMN domain_id INTEGER NOT NULL DEFAULT 1;

CREATE INDEX IF NOT EXISTS idx_bdopsflow_api_tests_domain_id ON bdopsflow_api_tests(domain_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_api_test_results_domain_id ON bdopsflow_api_test_results(domain_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_proto_files_domain_id ON bdopsflow_proto_files(domain_id);
CREATE INDEX IF NOT EXISTS idx_bdopsflow_certificates_domain_id ON bdopsflow_certificates(domain_id);
