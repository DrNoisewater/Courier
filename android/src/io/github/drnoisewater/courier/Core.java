package io.github.drnoisewater.courier;

/** The Go core in libcourier.so. All text crosses as UTF-8 bytes. */
final class Core {
    static {
        System.loadLibrary("courier");
    }

    static native byte[] start(byte[] dataDir, byte[] receiveDir, byte[] deviceName, byte[] timeZone, byte[] addrs);

    static native byte[] nextEvent();

    static native void network(byte[] addrs);
}
