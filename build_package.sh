#!/bin/bash

pyinstaller gstop.spec

rm -rf ./dist/gstop/psycopg2
rm -rf ./dist/gstop/libz.so.1

opengauss_dir="dependencies/opengauss"
tar -zxvf ${opengauss_dir}/openGauss-Libpq-6.0.2-openEuler20.03-aarch64.tar.gz -C ${opengauss_dir}
tar -zxvf ${opengauss_dir}/openGauss-Python-6.0.2-openEuler20.03-aarch64.tar.gz -C ${opengauss_dir}

\cp gstop.cfg ./dist/gstop
\cp -r ./dependencies/opengauss/psycopg2 ./dist/gstop
\cp -f ./dependencies/opengauss/lib/* ./dist/gstop

rm -rf ./dist/gstop/libssl.so
rm -rf ./dist/gstop/libcrypto.so

# use libz.so from build env
env_lib_dir="/var/standard/usr/local/core/app/lib"
libz_so="$(readlink ${env_lib_dir}/libz.so)"
\cp ${env_lib_dir}/${libz_so} ./dist/gstop
chmod 755 ./dist/gstop/${libz_so}

(cd ./dist && zip -r ../gstop_binary_v1.2_$(date +%Y%m%d).zip ./gstop/)