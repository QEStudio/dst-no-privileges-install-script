/*
 * Redirect /etc/ssl accesses to a CA bundle extracted under /home/container.
 *
 * SteamCMD hard-codes /etc/ssl/certs/ca-certificates.crt and does not honour
 * SSL_CERT_FILE.  Mini Debian containers often have no ca-certificates package
 * and the root filesystem is not writable, so we redirect /etc/ssl/* to the
 * bundle in the container directory via LD_PRELOAD.  SteamCMD itself is left
 * untouched so its self-update checksum verification keeps working.
 */
#define _GNU_SOURCE
#include <dirent.h>
#include <dlfcn.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <unistd.h>

static const char *redirect_path(const char *path, char *buf, size_t bufsz) {
    if (!path) {
        return path;
    }
    const char *root = getenv("DMP_SSL_ROOT");
    if (root &&
        strncmp(path, "/etc/ssl", 8) == 0 &&
        (path[8] == '\0' || path[8] == '/')) {
        int n = snprintf(buf, bufsz, "%s%s", root, path + 8);
        if (n > 0 && (size_t)n < bufsz) {
            return buf;
        }
    }
    /* Steam's breakpad crash handler hard-codes /tmp/dumps*; minimal
     * containers where only /home/container is writable cannot create it. */
    const char *tmp = getenv("DMP_TMP_ROOT");
    if (tmp && strncmp(path, "/tmp/dumps", 10) == 0) {
        int n = snprintf(buf, bufsz, "%s%s", tmp, path + 4);
        if (n > 0 && (size_t)n < bufsz) {
            return buf;
        }
    }
    return path;
}

#define WRAP_OPEN(NAME)                                                      \
    int NAME(const char *path, int flags, ...) {                             \
        static int (*real)(const char *, int, ...) = NULL;                   \
        if (!real) real = dlsym(RTLD_NEXT, #NAME);                           \
        char buf[4096];                                                      \
        const char *p = redirect_path(path, buf, sizeof(buf));               \
        if (flags & O_CREAT) {                                               \
            va_list ap;                                                      \
            va_start(ap, flags);                                             \
            mode_t mode = va_arg(ap, mode_t);                                \
            va_end(ap);                                                      \
            return real(p, flags, mode);                                     \
        }                                                                    \
        return real(p, flags);                                               \
    }

WRAP_OPEN(open)
WRAP_OPEN(open64)

#define WRAP_OPENAT(NAME)                                                    \
    int NAME(int dirfd, const char *path, int flags, ...) {                  \
        static int (*real)(int, const char *, int, ...) = NULL;              \
        if (!real) real = dlsym(RTLD_NEXT, #NAME);                           \
        char buf[4096];                                                      \
        const char *p = redirect_path(path, buf, sizeof(buf));               \
        if (flags & O_CREAT) {                                               \
            va_list ap;                                                      \
            va_start(ap, flags);                                             \
            mode_t mode = va_arg(ap, mode_t);                                \
            va_end(ap);                                                      \
            return real(dirfd, p, flags, mode);                              \
        }                                                                    \
        return real(dirfd, p, flags);                                        \
    }

WRAP_OPENAT(openat)
WRAP_OPENAT(openat64)

FILE *fopen(const char *path, const char *mode) {
    static FILE *(*real)(const char *, const char *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "fopen");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), mode);
}

FILE *fopen64(const char *path, const char *mode) {
    static FILE *(*real)(const char *, const char *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "fopen64");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), mode);
}

int access(const char *path, int mode) {
    static int (*real)(const char *, int) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "access");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), mode);
}

int faccessat(int dirfd, const char *path, int mode, int flags) {
    static int (*real)(int, const char *, int, int) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "faccessat");
    char buf[4096];
    return real(dirfd, redirect_path(path, buf, sizeof(buf)), mode, flags);
}

int __xstat(int ver, const char *path, struct stat *st) {
    static int (*real)(int, const char *, struct stat *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "__xstat");
    char buf[4096];
    return real(ver, redirect_path(path, buf, sizeof(buf)), st);
}

int __xstat64(int ver, const char *path, struct stat64 *st) {
    static int (*real)(int, const char *, struct stat64 *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "__xstat64");
    char buf[4096];
    return real(ver, redirect_path(path, buf, sizeof(buf)), st);
}

int __lxstat(int ver, const char *path, struct stat *st) {
    static int (*real)(int, const char *, struct stat *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "__lxstat");
    char buf[4096];
    return real(ver, redirect_path(path, buf, sizeof(buf)), st);
}

int __lxstat64(int ver, const char *path, struct stat64 *st) {
    static int (*real)(int, const char *, struct stat64 *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "__lxstat64");
    char buf[4096];
    return real(ver, redirect_path(path, buf, sizeof(buf)), st);
}

int stat(const char *path, struct stat *st) {
    static int (*real)(const char *, struct stat *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "stat");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), st);
}

int stat64(const char *path, struct stat64 *st) {
    static int (*real)(const char *, struct stat64 *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "stat64");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), st);
}

int lstat(const char *path, struct stat *st) {
    static int (*real)(const char *, struct stat *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "lstat");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), st);
}

int lstat64(const char *path, struct stat64 *st) {
    static int (*real)(const char *, struct stat64 *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "lstat64");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), st);
}

DIR *opendir(const char *path) {
    static DIR *(*real)(const char *) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "opendir");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)));
}

int mkdir(const char *path, mode_t mode) {
    static int (*real)(const char *, mode_t) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "mkdir");
    char buf[4096];
    return real(redirect_path(path, buf, sizeof(buf)), mode);
}

int mkdirat(int dirfd, const char *path, mode_t mode) {
    static int (*real)(int, const char *, mode_t) = NULL;
    if (!real) real = dlsym(RTLD_NEXT, "mkdirat");
    char buf[4096];
    return real(dirfd, redirect_path(path, buf, sizeof(buf)), mode);
}
