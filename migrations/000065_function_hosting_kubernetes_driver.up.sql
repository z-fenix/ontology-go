-- Allow KUBERNETES as an optional pluggable function hosting driver alongside DOCKER and EXTERNAL.
ALTER TABLE oms.function_package
  DROP CONSTRAINT IF EXISTS function_package_driver_check;
ALTER TABLE oms.function_package
  ADD CONSTRAINT function_package_driver_check CHECK (driver IN ('DOCKER', 'KUBERNETES', 'EXTERNAL'));

ALTER TABLE oms.function_release
  DROP CONSTRAINT IF EXISTS function_release_driver_check;
ALTER TABLE oms.function_release
  ADD CONSTRAINT function_release_driver_check CHECK (driver IN ('DOCKER', 'KUBERNETES', 'EXTERNAL'));
