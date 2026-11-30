\set astra_password `cat /run/secrets/astra_database_password`
CREATE ROLE astra LOGIN PASSWORD :'astra_password';
ALTER DATABASE astra OWNER TO astra;
