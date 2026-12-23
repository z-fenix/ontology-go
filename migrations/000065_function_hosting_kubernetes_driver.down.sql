ALTER TABLE oms.function_release
  DROP CONSTRAINT IF EXISTS function_release_driver_check;
ALTER TABLE oms.function_release
  ADD CONSTRAINT function_release_driver_check CHECK (driver IN ('DOCKER', 'EXTERNAL'));

ALTER TABLE oms.function_package
  DROP CONSTRAINT IF EXISTS function_package_driver_check;
ALTER TABLE oms.function_package
  ADD CONSTRAINT function_package_driver_check CHECK (driver IN ('DOCKER', 'EXTERNAL'));
