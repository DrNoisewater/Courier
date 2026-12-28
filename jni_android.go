package main

// The doorway between the Android app (Core.java) and Go. Text crosses as
// UTF-8 bytes, because JNI's own strings mangle emoji.

/*
#include <jni.h>

static jsize courier_len(JNIEnv *env, jbyteArray a) {
	return a ? (*env)->GetArrayLength(env, a) : 0;
}
static void courier_read(JNIEnv *env, jbyteArray a, jsize n, void *to) {
	(*env)->GetByteArrayRegion(env, a, 0, n, (jbyte *)to);
}
static jbyteArray courier_bytes(JNIEnv *env, const void *from, jsize n) {
	jbyteArray a = (*env)->NewByteArray(env, n);
	if (a && n) (*env)->SetByteArrayRegion(env, a, 0, n, (const jbyte *)from);
	return a;
}
*/
import "C"

import "unsafe"

func fromJava(env *C.JNIEnv, a C.jbyteArray) string {
	n := C.courier_len(env, a)
	if n == 0 {
		return ""
	}
	b := make([]byte, n)
	C.courier_read(env, a, n, unsafe.Pointer(&b[0]))
	return string(b)
}

func toJava(env *C.JNIEnv, s string) C.jbyteArray {
	b := []byte(s + "\x00") // never empty, so there is always a first byte to point at
	return C.courier_bytes(env, unsafe.Pointer(&b[0]), C.jsize(len(s)))
}

//export Java_io_github_drnoisewater_courier_Core_start
func Java_io_github_drnoisewater_courier_Core_start(env *C.JNIEnv, _ C.jclass, dataDir, receiveDir, name, zone, addrs C.jbyteArray) C.jbyteArray {
	return toJava(env, startPhone(fromJava(env, dataDir), fromJava(env, receiveDir), fromJava(env, name), fromJava(env, zone), fromJava(env, addrs)))
}

//export Java_io_github_drnoisewater_courier_Core_nextEvent
func Java_io_github_drnoisewater_courier_Core_nextEvent(env *C.JNIEnv, _ C.jclass) C.jbyteArray {
	return toJava(env, <-phoneEvents)
}

//export Java_io_github_drnoisewater_courier_Core_network
func Java_io_github_drnoisewater_courier_Core_network(env *C.JNIEnv, _ C.jclass, addrs C.jbyteArray) {
	phoneNetwork(fromJava(env, addrs))
}
